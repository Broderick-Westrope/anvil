package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

// slowRunnerTimeout bounds waits on real shell commands. Busy Windows CI
// runners can take more than 10s just to start a process, and these
// waits normally end in milliseconds, so a generous bound costs nothing.
const slowRunnerTimeout = 60 * time.Second

func newTestJobQueries(t *testing.T) *db.Queries {
	t.Helper()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	return db.New(conn)
}

func newTestJobLifecycle(t *testing.T, q db.Querier) *jobLifecycle {
	t.Helper()
	l, err := newJobLifecycle(q, filepath.Join(t.TempDir(), "jobs"), "")
	require.NoError(t, err)
	return l
}

// deadPid is the pid of a process that has exited.
func deadPid(t *testing.T) int64 {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	require.NoError(t, cmd.Run())
	return int64(cmd.Process.Pid)
}

func insertInstance(t *testing.T, q *db.Queries, id string, heartbeat time.Time, pid int64) {
	t.Helper()
	require.NoError(t, q.UpsertAnvilInstance(t.Context(), db.UpsertAnvilInstanceParams{
		ID:          id,
		Pid:         pid,
		StartedAt:   heartbeat.UnixMilli(),
		HeartbeatAt: heartbeat.UnixMilli(),
		StartToken:  startToken(pid),
	}))
}

// startToken is pid's start token, as its instance would have recorded it.
func startToken(pid int64) int64 {
	token, _ := jobstore.StartToken(int(pid))
	return token
}

func insertRunningJob(t *testing.T, q *db.Queries, sessionID, instanceID string) string {
	t.Helper()
	key, err := q.CreateBackgroundJob(t.Context(), db.CreateBackgroundJobParams{
		SessionID:  sessionID,
		Origin:     string(shell.OriginExplicit),
		Command:    "sleep 1000",
		WorkingDir: "/work",
		StartedAt:  time.Now().Add(-time.Hour).UnixMilli(),
		InstanceID: instanceID,
	})
	require.NoError(t, err)
	return jobstore.FormatID(key)
}

// insertFinishedJob creates a completed job with logBytes of output in
// both log files.
func insertFinishedJob(t *testing.T, l *jobLifecycle, q *db.Queries, completedAt time.Time, logBytes int) string {
	t.Helper()
	id := insertRunningJob(t, q, "session", l.store.InstanceID())
	key, _ := jobstore.ParseID(id)
	stdoutPath, stderrPath := jobstore.LogPaths(l.logDir, id)
	require.NoError(t, os.WriteFile(stdoutPath, make([]byte, logBytes), 0o600))
	require.NoError(t, os.WriteFile(stderrPath, nil, 0o600))
	n, err := q.FinalizeBackgroundJob(t.Context(), db.FinalizeBackgroundJobParams{
		CompletedAt: sql.NullInt64{Int64: completedAt.UnixMilli(), Valid: true},
		ExitCode:    sql.NullInt64{Valid: true},
		EndReason:   sql.NullString{String: shell.EndExited, Valid: true},
		LogBytes:    int64(logBytes),
		ID:          key,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	return id
}

func requireExpired(t *testing.T, l *jobLifecycle, id string, expired bool) {
	t.Helper()
	rec, ok, err := l.store.Get(t.Context(), id)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, expired, !rec.LogExpired.IsZero(), "job %s", id)
	stdoutPath, stderrPath := jobstore.LogPaths(l.logDir, id)
	for _, path := range []string{stdoutPath, stderrPath} {
		_, err := os.Stat(path)
		require.Equal(t, expired, os.IsNotExist(err), "%s: %v", path, err)
	}
}

func TestJobLifecycle_Recovery(t *testing.T) {
	t.Parallel()

	q := newTestJobQueries(t)
	l := newTestJobLifecycle(t, q)
	now := time.Now()
	staleHeartbeat := now.Add(-5 * time.Minute)
	insertInstance(t, q, "stale", staleHeartbeat, deadPid(t))
	insertInstance(t, q, "fresh", now, int64(os.Getppid()))
	// A live process whose heartbeat went stale, such as during a laptop
	// sleep, keeps its jobs and its row.
	insertInstance(t, q, "asleep", staleHeartbeat, int64(os.Getppid()))
	staleJob := insertRunningJob(t, q, "s", "stale")
	freshJob := insertRunningJob(t, q, "s", "fresh")
	asleepJob := insertRunningJob(t, q, "s", "asleep")
	missingJob := insertRunningJob(t, q, "s", "missing")

	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() { l.Close(context.Background()) })

	get := func(id string) jobstore.Record {
		rec, ok, err := l.store.Get(t.Context(), id)
		require.NoError(t, err)
		require.True(t, ok)
		return rec
	}

	stale := get(staleJob)
	require.Equal(t, shell.EndInterrupted, stale.EndReason)
	require.True(t, stale.Info.Done)
	require.False(t, stale.Remote)
	require.Equal(t, staleHeartbeat.UnixMilli(), stale.Info.CompletedAt.UnixMilli())

	fresh := get(freshJob)
	require.True(t, fresh.Remote)
	require.False(t, fresh.Info.Done)
	// Without start tokens a stale heartbeat still means dead.
	asleepAlive := startToken(int64(os.Getppid())) != 0
	require.Equal(t, !asleepAlive, get(asleepJob).Info.Done)

	missing := get(missingJob)
	require.Equal(t, shell.EndInterrupted, missing.EndReason)
	require.True(t, missing.Info.Done)

	running, err := q.ListRunningBackgroundJobs(t.Context())
	require.NoError(t, err)
	if asleepAlive {
		require.Len(t, running, 2)
	} else {
		require.Len(t, running, 1)
	}

	instances, err := q.ListAnvilInstances(t.Context())
	require.NoError(t, err)
	var ids []string
	for _, inst := range instances {
		ids = append(ids, inst.ID)
	}
	want := []string{"fresh", l.store.InstanceID()}
	if asleepAlive {
		want = append(want, "asleep")
	}
	require.ElementsMatch(t, want, ids)
}

func TestJobLifecycle_RetentionByAge(t *testing.T) {
	t.Parallel()

	q := newTestJobQueries(t)
	l := newTestJobLifecycle(t, q)
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }

	old := insertFinishedJob(t, l, q, now.Add(-15*24*time.Hour), 4)
	recent := insertFinishedJob(t, l, q, now.Add(-24*time.Hour), 4)

	require.NoError(t, l.sweep(t.Context()))
	requireExpired(t, l, old, true)
	requireExpired(t, l, recent, false)

	rec, _, err := l.store.Get(t.Context(), old)
	require.NoError(t, err)
	require.Equal(t, now.UnixMilli(), rec.LogExpired.UnixMilli())
}

func TestJobLifecycle_RetentionBySize(t *testing.T) {
	t.Parallel()

	q := newTestJobQueries(t)
	l := newTestJobLifecycle(t, q)
	now := time.Now()
	l.maxLogBytes = 10

	oldest := insertFinishedJob(t, l, q, now.Add(-3*time.Hour), 6)
	middle := insertFinishedJob(t, l, q, now.Add(-2*time.Hour), 6)
	newest := insertFinishedJob(t, l, q, now.Add(-time.Hour), 6)

	require.NoError(t, l.sweep(t.Context()))
	requireExpired(t, l, oldest, true)
	requireExpired(t, l, middle, true)
	requireExpired(t, l, newest, false)
}

// blockingJobQuerier blocks the heartbeat and sweeper inside their DB
// calls until their context is canceled, and fails the test if any DB
// call starts after stopped is set.
type blockingJobQuerier struct {
	*db.Queries
	t              *testing.T
	stopped        atomic.Bool
	heartbeatIn    chan struct{}
	sweepIn        chan struct{}
	heartbeatsDone atomic.Bool
	sweepsDone     atomic.Bool
	registered     atomic.Bool // Start's registration has passed through.
}

func (q *blockingJobQuerier) check() {
	if q.stopped.Load() {
		q.t.Error("job lifecycle touched the DB after Stop")
	}
}

func (q *blockingJobQuerier) UpsertAnvilInstance(ctx context.Context, arg db.UpsertAnvilInstanceParams) error {
	if q.registered.CompareAndSwap(false, true) {
		return q.Queries.UpsertAnvilInstance(ctx, arg)
	}
	q.check()
	select {
	case q.heartbeatIn <- struct{}{}:
	default:
	}
	<-ctx.Done()
	q.heartbeatsDone.Store(true)
	return ctx.Err()
}

func (q *blockingJobQuerier) ListBackgroundJobsWithLogsBefore(ctx context.Context, _ sql.NullInt64) ([]db.BackgroundJob, error) {
	q.check()
	select {
	case q.sweepIn <- struct{}{}:
	default:
	}
	<-ctx.Done()
	q.sweepsDone.Store(true)
	return nil, ctx.Err()
}

func (q *blockingJobQuerier) ListBackgroundJobLogsOldestFirst(ctx context.Context) ([]db.ListBackgroundJobLogsOldestFirstRow, error) {
	q.check()
	return q.Queries.ListBackgroundJobLogsOldestFirst(ctx)
}

func TestJobLifecycle_StopWaitsForGoroutines(t *testing.T) {
	t.Parallel()

	q := &blockingJobQuerier{
		Queries:     newTestJobQueries(t),
		t:           t,
		heartbeatIn: make(chan struct{}, 1),
		sweepIn:     make(chan struct{}, 1),
	}
	l := newTestJobLifecycle(t, q)
	l.heartbeatInterval = time.Millisecond
	l.sweepInterval = time.Millisecond
	require.NoError(t, l.Start(t.Context()))

	for _, ch := range []chan struct{}{q.heartbeatIn, q.sweepIn} {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			l.Stop()
			t.Fatal("heartbeat or sweeper never ran")
		}
	}

	l.Stop()
	require.True(t, q.heartbeatsDone.Load(), "Stop returned before the heartbeat goroutine")
	require.True(t, q.sweepsDone.Load(), "Stop returned before the sweeper goroutine")
	q.stopped.Store(true)

	// Once closed, the store answers without touching the database.
	l.store.Close()
	_, _, err := l.store.Get(t.Context(), "001")
	require.ErrorIs(t, err, jobstore.ErrClosed)
}

func TestFinishJobs_RecordsAnvilExitAndFencesDB(t *testing.T) {
	t.Parallel()

	q := newTestJobQueries(t)
	l := newTestJobLifecycle(t, q)
	require.NoError(t, l.Start(t.Context()))
	events := jobevents.NewStore(nil)
	require.NoError(t, events.Persist(t.Context(), q, l.store.InstanceID()))
	mgr := shell.NewBackgroundShellManager()
	mgr.SetRecorder(l.store)
	mgr.SetEventSink(events)

	publish := func(command string) (*shell.BackgroundShell, string) {
		bs, err := mgr.Start(context.Background(), t.TempDir(), nil, command, "")
		require.NoError(t, err)
		id, err := mgr.Publish(t.Context(), bs.ID(), shell.PublishOptions{SessionID: "sess", Origin: shell.OriginExplicit})
		require.NoError(t, err)
		_, ok := jobstore.ParseID(id)
		require.True(t, ok, "job %s was not persisted", id)
		return bs, id
	}
	finished, finishedID := publish("echo done")
	finished.Wait()
	require.Eventually(t, func() bool { return events.HasPending("sess", nil) }, slowRunnerTimeout, 10*time.Millisecond)
	running, runningID := publish("sleep 30")

	app := &App{jobs: l, jobEvents: events}
	mgr.BeginShutdown()
	ctx, cancel := context.WithTimeout(t.Context(), slowRunnerTimeout)
	defer cancel()
	exited, abandoned := mgr.KillAll(ctx)
	require.Contains(t, exited, runningID)
	require.Empty(t, abandoned)
	require.True(t, running.IsDone())
	app.finishJobs(mgr, exited, abandoned)

	_, _, err := l.store.Get(t.Context(), runningID)
	require.ErrorIs(t, err, jobstore.ErrClosed)

	reader, err := jobstore.New(q, l.logDir, "")
	require.NoError(t, err)
	get := func(id string) jobstore.Record {
		rec, ok, err := reader.Get(t.Context(), id)
		require.NoError(t, err)
		require.True(t, ok)
		return rec
	}
	require.Equal(t, shell.EndAnvilExit, get(runningID).EndReason)
	require.False(t, get(runningID).ExitCodeKnown, "a job Anvil killed has no meaningful exit code")
	require.True(t, get(finishedID).ExitCodeKnown)
	require.Equal(t, shell.EndExited, get(finishedID).EndReason)

	instances, err := q.ListAnvilInstances(t.Context())
	require.NoError(t, err)
	require.Empty(t, instances, "the instance row must be removed on shutdown")

	rows, err := q.ListUndeliveredBackgroundJobEvents(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1, "the pending completion event must survive shutdown")
	require.Equal(t, finishedID, jobstore.FormatID(rows[0].JobID))

	// Nothing reaches the database after shutdown.
	events.JobCompleted(shell.JobInfo{ID: runningID, SessionID: "sess", Done: true}, "")
	_, err = mgr.Publish(t.Context(), "run-0", shell.PublishOptions{SessionID: "sess"})
	require.Error(t, err)
	rows, err = q.ListUndeliveredBackgroundJobEvents(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
}

func TestShutdownEndReason(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		job  shell.UnfinalizedJob
		want string
	}{
		{"exited", shell.UnfinalizedJob{ID: "001", Info: shell.JobInfo{Done: true}}, shell.EndAnvilExit},
		{"abandoned", shell.UnfinalizedJob{ID: "002", EndReason: shell.EndAnvilExit}, shell.EndAbandoned},
		{"decided", shell.UnfinalizedJob{ID: "003", EndReason: shell.EndKilled}, shell.EndKilled},
		{"unknown running", shell.UnfinalizedJob{ID: "004"}, shell.EndAbandoned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, shutdownEndReason(tc.job, []string{"001"}, []string{"002"}))
		})
	}
}

func TestJobLifecycle_HeartbeatRestoresADeletedRow(t *testing.T) {
	t.Parallel()

	q := newTestJobQueries(t)
	l := newTestJobLifecycle(t, q)
	l.heartbeatInterval = time.Millisecond
	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() { l.Close(context.Background()) })
	require.NoError(t, q.DeleteAnvilInstance(t.Context(), l.store.InstanceID()))

	require.Eventually(t, func() bool {
		instances, err := q.ListAnvilInstances(t.Context())
		require.NoError(t, err)
		return len(instances) == 1 && instances[0].ID == l.store.InstanceID() && instances[0].Pid == int64(os.Getpid())
	}, 5*time.Second, time.Millisecond)
}

func TestJobLifecycle_ASlowTickDoesNotHoldUpTheHeartbeat(t *testing.T) {
	t.Parallel()

	q := newTestJobQueries(t)
	l := newTestJobLifecycle(t, q)
	l.heartbeatInterval = time.Millisecond
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	l.setOnTick(func(ctx context.Context) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() {
		close(release)
		l.Close(context.Background())
	})

	<-entered
	first, err := q.ListAnvilInstances(t.Context())
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		now, err := q.ListAnvilInstances(t.Context())
		return err == nil && len(now) == 1 && now[0].HeartbeatAt > first[0].HeartbeatAt
	}, 5*time.Second, time.Millisecond, "the heartbeat keeps beating while adoption is busy")
}

func TestJobLifecycle_AnExtraTickWaitsForTheOneRunning(t *testing.T) {
	t.Parallel()

	l := newTestJobLifecycle(t, newTestJobQueries(t))
	release := make(chan struct{})
	var passes atomic.Int32
	l.setOnTick(func(context.Context) {
		passes.Add(1)
		<-release
	})

	l.tick(t.Context())
	l.tick(t.Context())
	require.Eventually(t, func() bool { return passes.Load() == 1 }, 5*time.Second, time.Millisecond)
	close(release)
	l.Stop()
	require.EqualValues(t, 1, passes.Load(), "one pass at a time")
}

func TestJobLifecycle_RecoversAnInstanceExactlyAtTheLiveWindow(t *testing.T) {
	t.Parallel()

	q := newTestJobQueries(t)
	l := newTestJobLifecycle(t, q)
	now := time.UnixMilli(time.Now().UnixMilli())
	l.now = func() time.Time { return now }
	insertInstance(t, q, "edge", now.Add(-jobstore.InstanceLiveWindow), deadPid(t))
	job := insertRunningJob(t, q, "s", "edge")

	require.NoError(t, l.Start(t.Context()))
	t.Cleanup(func() { l.Close(context.Background()) })

	rec, ok, err := l.store.Get(t.Context(), job)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, shell.EndInterrupted, rec.EndReason)
	instances, err := q.ListAnvilInstances(t.Context())
	require.NoError(t, err)
	for _, inst := range instances {
		require.NotEqual(t, "edge", inst.ID, "recovery removed the dead instance's row")
	}
}

// failingHeartbeats lets the instance register, then fails every
// heartbeat.
type failingHeartbeats struct {
	*db.Queries
	registered atomic.Bool
}

func (q *failingHeartbeats) UpsertAnvilInstance(ctx context.Context, arg db.UpsertAnvilInstanceParams) error {
	if q.registered.CompareAndSwap(false, true) {
		return q.Queries.UpsertAnvilInstance(ctx, arg)
	}
	return errors.New("database is locked")
}

// heartbeatWarnings runs a lifecycle on q for a few beats and returns the
// heartbeat warnings it logged. It swaps the default logger, so its
// callers can't run in parallel.
func heartbeatWarnings(t *testing.T, q db.Querier) string {
	t.Helper()
	var buf bytes.Buffer
	var mu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	l := newTestJobLifecycle(t, q)
	l.heartbeatInterval = time.Millisecond
	require.NoError(t, l.Start(t.Context()))
	time.Sleep(50 * time.Millisecond)
	l.Close(context.Background())
	mu.Lock()
	defer mu.Unlock()
	var warnings []string
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.Contains(line, "Failed to record Anvil instance heartbeat") {
			warnings = append(warnings, line)
		}
	}
	return strings.Join(warnings, "\n")
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

type failingUnregister struct{ *db.Queries }

func (failingUnregister) DeleteAnvilInstance(context.Context, string) error {
	return errors.New("database is locked")
}

// Swaps the default logger, so not parallel.
func TestJobLifecycle_WarnsOnlyWhenItCantUnregister(t *testing.T) {
	const warning = "Failed to unregister Anvil instance"
	tests := map[string]struct {
		q    func(*db.Queries) db.Querier
		want bool
	}{
		"unregistered":   {q: func(q *db.Queries) db.Querier { return q }},
		"database fails": {q: func(q *db.Queries) db.Querier { return failingUnregister{q} }, want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			logs := capturedLogs(t)
			l := newTestJobLifecycle(t, tc.q(newTestJobQueries(t)))
			require.NoError(t, l.Start(t.Context()))

			l.Close(context.Background())

			require.Equal(t, tc.want, strings.Contains(logs(), warning), logs())
		})
	}
}

// Swaps the default logger, so not parallel.
func TestJobLifecycle_WarnsOnlyWhenAHeartbeatFails(t *testing.T) {
	require.Empty(t, heartbeatWarnings(t, newTestJobQueries(t)), "healthy heartbeats say nothing")
	require.NotEmpty(t, heartbeatWarnings(t, &failingHeartbeats{Queries: newTestJobQueries(t)}))
}

func TestJobLifecycle_ARestartCarriesItsInstanceToTheNextProcess(t *testing.T) {
	t.Parallel()
	q := newTestJobQueries(t)
	logDir := filepath.Join(t.TempDir(), "jobs")
	old, err := newJobLifecycle(q, logDir, "")
	require.NoError(t, err)
	require.NoError(t, old.Start(t.Context()))
	self := jobstore.Runner{InstanceID: old.store.InstanceID(), PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
	restarts := restart.NewStore(q)
	require.NoError(t, restarts.SaveMarker(t.Context(), restart.Marker{Owner: self, SessionID: "sess", TurnID: "t1"}))

	old.keepInstance()
	old.Close(context.Background())
	instances, err := q.ListAnvilInstances(t.Context())
	require.NoError(t, err)
	require.Len(t, instances, 1, "the restart keeps its instance registered")

	next, err := newJobLifecycle(q, logDir, self.InstanceID)
	require.NoError(t, err)
	require.NoError(t, next.Start(t.Context()))
	t.Cleanup(func() { next.Close(context.Background()) })

	require.Equal(t, self.InstanceID, next.store.InstanceID())
	markers, err := restarts.Markers(t.Context(), next.store.InstanceID())
	require.NoError(t, err)
	require.Len(t, markers, 1)
	owner := markers[0].Owner
	require.False(t, jobstore.InstanceDead(owner.InstanceID, owner.PID, owner.StartToken, jobstore.HeartbeatUnknown, next.store.InstanceID()),
		"the next process sees the markers it carried as its own")
}

func TestJobLifecycle_CloseUnregistersTheInstance(t *testing.T) {
	t.Parallel()
	q := newTestJobQueries(t)
	l := newTestJobLifecycle(t, q)
	require.NoError(t, l.Start(t.Context()))

	l.Close(context.Background())

	instances, err := q.ListAnvilInstances(t.Context())
	require.NoError(t, err)
	require.Empty(t, instances)
}
