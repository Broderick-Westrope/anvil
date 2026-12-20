package app

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

type drainRecorder struct {
	agent.Coordinator
	deadline    time.Duration
	opts        agent.DrainOptions
	resumed     bool
	strandedDir string
}

func (d *drainRecorder) Drain(_ context.Context, deadline time.Duration, opts agent.DrainOptions) error {
	d.deadline, d.opts = deadline, opts
	if opts.AtStart != nil {
		opts.AtStart()
	}
	return nil
}

func (d *drainRecorder) ResumeAfterRestart(context.Context) error {
	d.resumed = true
	return nil
}

func (d *drainRecorder) ResumeStranded(_ context.Context, dir string) error {
	d.strandedDir = dir
	return nil
}

func TestResumeStrandedTakesTheStrandedWorkOfTheHostsDirectory(t *testing.T) {
	t.Parallel()
	coord := &drainRecorder{}
	app := &App{AgentCoordinator: coord}

	require.NoError(t, app.ResumeStranded(t.Context(), "/work/repo"))

	require.Equal(t, "/work/repo", coord.strandedDir)
}

type completedJobs struct{ infos chan shell.JobInfo }

func (c completedJobs) JobCompleted(info shell.JobInfo, _ string)  { c.infos <- info }
func (completedJobs) WatchReplaced(string, uint64)                 {}
func (completedJobs) PatternMatched(shell.JobInfo, uint64, string) {}

func TestDrainKillsShellJobsForTheRestartOnceAdmissionStops(t *testing.T) {
	t.Parallel()
	mgr := shell.NewBackgroundShellManager()
	sink := completedJobs{infos: make(chan shell.JobInfo, 1)}
	mgr.SetEventSink(sink)
	bs, err := mgr.Start(context.Background(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	_, err = mgr.Publish(t.Context(), bs.ID(), shell.PublishOptions{SessionID: "sess", Origin: shell.OriginExplicit})
	require.NoError(t, err)
	require.Len(t, mgr.ListRunning(), 1, "the restart lists the job it will kill")
	fg, err := mgr.Start(context.Background(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = mgr.Kill(fg.ID()) })
	coord := &drainRecorder{}
	app := &App{AgentCoordinator: coord}

	require.NoError(t, app.drain(t.Context(), mgr, agent.DefaultDrainDeadline, agent.DrainOptions{}))

	require.Equal(t, agent.DefaultDrainDeadline, coord.deadline)
	require.True(t, bs.IsDone())
	select {
	case info := <-sink.infos:
		require.Equal(t, shell.EndRestart, info.EndReason)
	case <-time.After(slowRunnerTimeout):
		t.Fatal("the job's session never heard it ended")
	}
	require.Empty(t, mgr.ListRunning())
	require.False(t, fg.IsDone(), "a foreground shell finishes inside its step")

	require.NoError(t, app.resumeAfterRestart(t.Context(), mgr))
	require.True(t, coord.resumed)
	held, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.NoError(t, mgr.WaitOutRestart(held, fg), "resuming in place lets shells become jobs again")
}

func TestAnAppCarriesOnAsTheInstanceARestartPassedIt(t *testing.T) {
	t.Setenv("ANVIL_GLOBAL_CONFIG", t.TempDir())
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	t.Setenv("ANVIL_CACHE_DIR", t.TempDir())
	t.Setenv("ANVIL_DISABLE_PROVIDER_AUTO_UPDATE", "1")
	store, err := config.Load(t.TempDir(), t.TempDir(), false)
	require.NoError(t, err)
	store.Config().Providers.Reset(map[string]config.ProviderConfig{})
	store.Overrides().InstanceID = "feedbeef"
	conn, err := db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	app, err := New(t.Context(), conn, store)
	require.NoError(t, err)
	require.Equal(t, "feedbeef", app.InstanceID())

	app.KeepInstance()
	app.Shutdown()

	conn, err = db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.ReleaseGlobal() })
	instances, err := db.New(conn).ListAnvilInstances(t.Context())
	require.NoError(t, err)
	require.Len(t, instances, 1)
	require.Equal(t, "feedbeef", instances[0].ID)
	require.Equal(t, int64(os.Getpid()), instances[0].Pid)
}

type openedRecorder struct {
	agent.Coordinator
	mu     sync.Mutex
	opened []string
}

func (o *openedRecorder) ResumeStrandedSession(_ context.Context, sessionID string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.opened = append(o.opened, sessionID)
	return nil
}

func (o *openedRecorder) got() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.opened)
}

func TestTheFirstClientOpeningASessionRecoversItsStrandedWork(t *testing.T) {
	t.Parallel()
	coord := &openedRecorder{}
	app := &App{AgentCoordinator: coord, globalCtx: t.Context()}

	app.SetClientPresence("web", topSession, Presence{Open: false})
	app.SetClientPresence("web", topSession, Presence{Open: true})
	app.SetClientPresence("tui", topSession, Presence{Open: true})

	require.Eventually(t, func() bool { return len(coord.got()) > 0 }, slowRunnerTimeout, time.Millisecond)
	require.Never(t, func() bool { return len(coord.got()) > 1 }, 50*time.Millisecond, time.Millisecond)
	require.Equal(t, []string{topSession}, coord.got())
}

type failingStranded struct{ agent.Coordinator }

func (failingStranded) ResumeStrandedSession(context.Context, string) error {
	return errors.New("database is locked")
}

// Swaps the default logger, so not parallel.
func TestOpeningASessionWarnsWhenItsStrandedWorkCantBeRecovered(t *testing.T) {
	logs := capturedLogs(t)
	app := &App{AgentCoordinator: failingStranded{}, globalCtx: t.Context()}

	app.SetClientPresence("web", topSession, Presence{Open: true})

	require.Eventually(t, func() bool {
		return strings.Contains(logs(), "Failed to recover work a dead Anvil process left in the session")
	}, 5*time.Second, time.Millisecond)
}

type abandonRecorder struct {
	agent.Coordinator
	why string
}

func (a *abandonRecorder) AbandonRestart(_ context.Context, why string) error {
	a.why = why
	return nil
}

func TestAbandonRestartTellsTheCoordinatorWhy(t *testing.T) {
	t.Parallel()
	require.NoError(t, (&App{}).AbandonRestart(t.Context(), "no coordinator"))

	coord := &abandonRecorder{}
	require.NoError(t, (&App{AgentCoordinator: coord}).AbandonRestart(t.Context(), "drain timed out"))

	require.Equal(t, "drain timed out", coord.why)
}
