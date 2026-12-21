package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

// fakeWakeAgent mimics the session agent's RunWake: it refuses when
// eligible is false and otherwise returns err (nil means it woke and
// delivered the session's pending events).
type fakeWakeAgent struct {
	store  *jobevents.Store // Wakes deliver the session's pending events.
	mu     sync.Mutex
	err    error
	before func(sessionID string) // Runs before eligible is checked.
	tries  []string
	wakes  []string
	holds  []string
	// heldFor are sources held for another branch.
	heldFor   map[string]struct{}
	refuse    bool
	leads     map[string]struct{}
	leadWakes []string
	compact   func(ctx context.Context, sessionID string) (time.Time, error)
	compacted []string
	activeAt  []time.Time
}

func (f *fakeWakeAgent) WakeLead(_ context.Context, sessionID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.leads[sessionID]; !ok {
		return false
	}
	f.leadWakes = append(f.leadWakes, sessionID)
	return true
}

func (f *fakeWakeAgent) leadWakeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.leadWakes)
}

func (f *fakeWakeAgent) CompactWhenIdle(ctx context.Context, sessionID string, activeAt time.Time) (time.Time, error) {
	f.mu.Lock()
	f.compacted = append(f.compacted, sessionID)
	f.activeAt = append(f.activeAt, activeAt)
	compact := f.compact
	f.mu.Unlock()
	if compact == nil {
		return time.Time{}, nil
	}
	return compact(ctx, sessionID)
}

func (f *fakeWakeAgent) compactions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.compacted
}

func (f *fakeWakeAgent) WakeAllowed(string, jobevents.Deliverable) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.refuse
}

func (f *fakeWakeAgent) DeliverableNotices(context.Context, string) (jobevents.Deliverable, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	heldFor := f.heldFor
	return func(id string) bool {
		_, held := heldFor[id]
		return !held
	}, nil
}

func (f *fakeWakeAgent) HoldWake(_ context.Context, sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holds = append(f.holds, sessionID)
}

func (f *fakeWakeAgent) held() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.holds
}

func (f *fakeWakeAgent) RunWake(_ context.Context, sessionID string, eligible func() bool) (*fantasy.AgentResult, error) {
	f.mu.Lock()
	before := f.before
	f.mu.Unlock()
	if before != nil {
		before(sessionID)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tries = append(f.tries, sessionID)
	if !eligible() {
		return nil, agent.ErrWakeNotAllowed
	}
	if f.err != nil {
		return nil, f.err
	}
	f.wakes = append(f.wakes, sessionID)
	events, _ := f.store.Claim(sessionID, 100, nil)
	ids := make([]string, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.ID)
	}
	f.store.MarkDelivered(ids)
	return &fantasy.AgentResult{}, nil
}

func (f *fakeWakeAgent) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeWakeAgent) counts() (tries, wakes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.tries), len(f.wakes)
}

type fakeSessions map[string]session.Session

func (f fakeSessions) Get(_ context.Context, id string) (session.Session, error) {
	s, ok := f[id]
	if !ok {
		return session.Session{}, errors.New("not found")
	}
	return s, nil
}

type wakerFixture struct {
	waker *jobWaker
	agent *fakeWakeAgent
	store *jobevents.Store
}

const (
	topSession       = "top"
	childSession     = "child"
	siblingSession   = "sibling"
	elsewhereSession = "elsewhere"
	hostDir          = "/work"
)

func newWakerFixture(t *testing.T) *wakerFixture {
	t.Helper()
	owners := map[string]string{
		"J-top": topSession, "J-child": childSession, "J-sibling": siblingSession, "J-elsewhere": elsewhereSession,
	}
	return newWakerFixtureOn(t, jobevents.NewStore(func(id string) (string, bool) {
		s, ok := owners[id]
		return s, ok
	}))
}

func newWakerFixtureOn(t *testing.T, store *jobevents.Store) *wakerFixture {
	t.Helper()
	sessions := fakeSessions{
		topSession:       {ID: topSession, WorkingDir: hostDir},
		childSession:     {ID: childSession, ParentSessionID: topSession, WorkingDir: hostDir},
		siblingSession:   {ID: siblingSession, WorkingDir: hostDir},
		elsewhereSession: {ID: elsewhereSession, WorkingDir: "/other"},
	}
	f := &wakerFixture{
		waker: newJobWaker(store, sessions),
		agent: &fakeWakeAgent{store: store},
		store: store,
	}
	f.waker.setAgent(f.agent)
	f.waker.enabled.Store(true)
	f.waker.shellWakes.Store(true)
	t.Cleanup(func() { f.waker.wait(context.Background()) })
	return f
}

func (f *wakerFixture) complete(jobID, sessionID string) {
	f.store.JobCompleted(shell.JobInfo{ID: jobID, SessionID: sessionID, Done: true}, "")
}

// checkNow runs one synchronous wake decision and waits for any wake it
// started, so the fake's counts are final.
func (f *wakerFixture) checkNow(t *testing.T, sessionID string) (tries, wakes int) {
	t.Helper()
	f.waker.check(t.Context(), sessionID)
	require.True(t, f.waker.wait(t.Context()))
	return f.agent.counts()
}

func (f *wakerFixture) startLoop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.waker.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func (f *wakerFixture) requireWakes(t *testing.T, n int) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, wakes := f.agent.counts()
		return wakes == n
	}, 5*time.Second, 5*time.Millisecond)
}

func TestJobWaker_IdleOpenSessionWakesOnEvent(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.startLoop(t)

	f.waker.SetComposerState(topSession, true, false, false)
	f.complete("J-top", topSession)
	f.requireWakes(t, 1)
}

func TestJobWaker_NotOpenNeverWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)

	f.waker.SetComposerState(topSession, true, false, false)
	f.waker.SetComposerState(topSession, false, false, false)
	tries, _ = f.checkNow(t, topSession)
	require.Zero(t, tries)
}

func TestJobWaker_BusyThenIdleWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)
	f.complete("J-top", topSession)

	f.agent.setErr(agent.ErrSessionBusy)
	tries, wakes := f.checkNow(t, topSession)
	require.Equal(t, 1, tries)
	require.Zero(t, wakes)

	// The busy run ends and reports idle through OnIdle.
	f.agent.setErr(nil)
	f.startLoop(t)
	f.waker.trigger(topSession)
	f.requireWakes(t, 1)
}

func TestJobWaker_DraftBlocksUntilCleared(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, true, false)
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)

	f.startLoop(t)
	f.waker.SetComposerState(topSession, true, false, false)
	f.requireWakes(t, 1)
}

func TestJobWaker_NavigatingBlocks(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, true)
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)
}

func TestJobWaker_TellsTheAgentWhenTheComposerHoldsAWake(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		open, hasDraft, navigating bool
		disabled, shutDown         bool
		want                       []string
	}{
		"a draft":                   {open: true, hasDraft: true, want: []string{topSession}},
		"branch navigation":         {open: true, navigating: true, want: []string{topSession}},
		"an idle composer":          {open: true},
		"a closed session":          {},
		"a draft with wakes off":    {open: true, hasDraft: true, disabled: true},
		"a draft after a shut down": {open: true, hasDraft: true, shutDown: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWakerFixture(t)
			f.waker.SetComposerState(topSession, tc.open, tc.hasDraft, tc.navigating)
			f.complete("J-top", topSession)
			f.waker.enabled.Store(!tc.disabled)
			if tc.shutDown {
				f.waker.close()
			}

			f.checkNow(t, topSession)

			require.Equal(t, tc.want, f.agent.held())
		})
	}
}

// The composer can clear its draft between check's eligibility test and
// its hold, which take the lock separately.
func TestJobWaker_AComposerClearedBeforeTheHoldHoldsNothing(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)

	f.waker.heldByComposer(t.Context(), topSession)

	require.Empty(t, f.agent.held())
}

func TestJobWaker_EligibilityRecheckedAtWake(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)
	f.complete("J-top", topSession)
	// The user starts typing between the decision and the wake.
	f.agent.before = func(id string) { f.waker.SetComposerState(id, true, true, false) }

	tries, wakes := f.checkNow(t, topSession)
	require.Equal(t, 1, tries)
	require.Zero(t, wakes)
}

func TestJobWaker_ChildSessionNeverWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(childSession, true, false, false)
	f.complete("J-child", childSession)

	tries, _ := f.checkNow(t, childSession)
	require.Zero(t, tries)
}

func TestJobWaker_DisabledNeverWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.enabled.Store(false)
	f.waker.SetComposerState(topSession, true, false, false)
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)
}

func TestJobWaker_ClosedNeverWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)
	f.complete("J-top", topSession)
	f.waker.close()

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)
}

func TestJobWaker_NothingPendingNeverWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)
}

func TestEnableJobWake_FollowsConfig(t *testing.T) {
	t.Parallel()

	newApp := func(t *testing.T) *App {
		t.Helper()
		store, err := config.Init(t.TempDir(), "", false)
		require.NoError(t, err)
		return &App{config: store, jobWaker: newJobWaker(jobevents.NewStore(nil), fakeSessions{})}
	}

	t.Run("default wakes only for child results", func(t *testing.T) {
		t.Parallel()
		app := newApp(t)
		app.Config().Options.BackgroundJobs = nil
		app.EnableJobWake()
		require.True(t, app.jobWaker.enabled.Load())
		require.False(t, app.jobWaker.shellWakes.Load())
	})
	t.Run("wake_on_event enables shell wakes", func(t *testing.T) {
		t.Parallel()
		app := newApp(t)
		enabled := true
		app.Config().Options.BackgroundJobs = &config.BackgroundJobsOptions{WakeOnEvent: &enabled}
		app.EnableJobWake()
		require.True(t, app.jobWaker.enabled.Load())
		require.True(t, app.jobWaker.shellWakes.Load())
	})
}

func TestJobWaker_WaitIsBounded(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)
	f.complete("J-top", topSession)
	entered := make(chan struct{})
	release := make(chan struct{})
	f.agent.before = func(string) {
		close(entered)
		<-release
	}

	f.waker.check(t.Context(), topSession)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no wake started")
	}
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	require.False(t, f.waker.wait(expired), "a wake run still in flight")

	close(release)
	require.True(t, f.waker.wait(t.Context()))
	_, wakes := f.agent.counts()
	require.Equal(t, 1, wakes)
}

// pausedWakeAgent mimics a coordinator whose Pause is never resumed: each
// RunWake waits for admission until its context is done.
type pausedWakeAgent struct {
	entered chan struct{}
}

func (p *pausedWakeAgent) WakeAllowed(string, jobevents.Deliverable) bool { return true }

func (p *pausedWakeAgent) RunWake(ctx context.Context, _ string, _ func() bool) (*fantasy.AgentResult, error) {
	close(p.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (*pausedWakeAgent) HoldWake(context.Context, string) {}

func (*pausedWakeAgent) WakeLead(context.Context, string) bool { return false }

func (*pausedWakeAgent) CompactWhenIdle(context.Context, string, time.Time) (time.Time, error) {
	return time.Time{}, nil
}

func (*pausedWakeAgent) DeliverableNotices(context.Context, string) (jobevents.Deliverable, error) {
	return nil, nil
}

func TestJobWaker_ShutdownCancelsWakeBlockedBehindPause(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	paused := &pausedWakeAgent{entered: make(chan struct{})}
	f.waker.setAgent(paused)
	f.waker.SetComposerState(topSession, true, false, false)
	f.complete("J-top", topSession)

	// The app context outlives shutdown, as it does in App.Shutdown.
	f.waker.check(context.Background(), topSession)
	select {
	case <-paused.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no wake started")
	}

	// Mirror App.Shutdown: close the waker, then wait for wakes within the
	// shared 5-second shutdown budget.
	start := time.Now()
	f.waker.close()
	shutdownCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.True(t, f.waker.wait(shutdownCtx))
	require.Less(t, time.Since(start), 500*time.Millisecond)
}

func TestJobWaker_ShellEventsDoNotWakeWithShellWakesOff(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.shellWakes.Store(false)
	f.waker.SetComposerState(topSession, true, false, false)
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)
}

func TestJobWaker_ChildResultWakesWithShellWakesOff(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.shellWakes.Store(false)
	f.waker.SetComposerState(topSession, true, false, false)
	f.store.AddChildResult(jobevents.ChildResult{CallID: "c1", SessionID: topSession, Text: "done", Wake: jobevents.WakeCapped})

	tries, _ := f.checkNow(t, topSession)
	require.Equal(t, 1, tries)
}

func TestJobWaker_AHeldResultDoesNotWake(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.agent.heldFor = map[string]struct{}{"c1": {}, "J-top": {}}
	f.waker.SetComposerState(topSession, true, false, false)
	f.store.AddChildResult(jobevents.ChildResult{CallID: "c1", SessionID: topSession, Text: "done", Wake: jobevents.WakeFree})
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)
}

func TestJobWaker_NonWakingChildResultWaits(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)
	f.store.AddChildResult(jobevents.ChildResult{CallID: "c1", SessionID: topSession, Text: "cancelled"})

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries)
}

// adoptRecorder records adoption passes.
type adoptRecorder struct {
	agent.Coordinator
	adopted chan struct{}
}

func (a *adoptRecorder) AdoptBackgroundCalls(context.Context) { a.adopted <- struct{}{} }

func TestEnableJobWake_AdoptsOrphanedBackgroundCallsAtOnce(t *testing.T) {
	t.Parallel()
	store, err := config.Init(t.TempDir(), "", false)
	require.NoError(t, err)
	rec := &adoptRecorder{adopted: make(chan struct{}, 1)}
	app := &App{
		config: store, jobWaker: newJobWaker(jobevents.NewStore(nil), fakeSessions{}),
		AgentCoordinator: rec, jobs: &jobLifecycle{}, globalCtx: t.Context(),
	}

	app.EnableJobWake()

	select {
	case <-rec.adopted:
	case <-time.After(5 * time.Second):
		t.Fatal("a restart straight after a crash waits a heartbeat for its interrupted notices")
	}
}

func TestJobWaker_AReservedResultHoldsBackShellWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)
	f.store.ReserveChildResult("c1", topSession)
	f.complete("J-top", topSession)

	tries, _ := f.checkNow(t, topSession)
	require.Zero(t, tries, "a wake now would deliver nothing and wake again at once")
}

func TestCoordinatorOptionsOfferBackgroundTasksRunnerClaimsAndRestartsOnlyWithJobPersistence(t *testing.T) {
	t.Parallel()
	app := &App{jobWaker: newJobWaker(jobevents.NewStore(nil), fakeSessions{})}
	require.Len(t, app.coordinatorOptions(), 3, "secrets, the network wait and the herdr tab, which need no job store")

	app.jobs = newTestJobLifecycle(t, newTestJobQueries(t))
	require.Len(t, app.coordinatorOptions(), 6)
}

func TestCoordinatorOptionsCheckAHostsDirectory(t *testing.T) {
	t.Parallel()
	store, err := config.Init(t.TempDir(), t.TempDir(), false)
	require.NoError(t, err)
	app := &App{jobWaker: newJobWaker(jobevents.NewStore(nil), fakeSessions{}), config: store}
	require.Len(t, app.coordinatorOptions(), 3)

	store.Overrides().DirCheck = func() error { return nil }

	require.Len(t, app.coordinatorOptions(), 4)
}

func TestAppHerdrTabNamesTheViewersTab(t *testing.T) {
	t.Parallel()
	app := &App{}
	require.Empty(t, app.HerdrTab(topSession), "no client views the session yet")

	app.SetClientPresence("web", topSession, Presence{Open: true, HerdrTab: "tab-1"})
	require.Equal(t, "tab-1", app.HerdrTab(topSession))
}

func TestAdoptingBeforeTheCoordinatorExistsDoesNothing(t *testing.T) {
	t.Parallel()
	(&App{}).adoptBackgroundCalls(t.Context())
}

func TestAppViewedSessionsAreTheOnesAClientHasOpen(t *testing.T) {
	t.Parallel()
	app := &App{}
	require.Empty(t, app.ViewedSessions())

	app.SetClientPresence("a", siblingSession, Presence{Open: true})
	app.SetClientPresence("b", topSession, Presence{Open: true})
	app.SetClientPresence("c", childSession, Presence{Open: true})
	app.SetClientPresence("c", childSession, Presence{})
	require.Equal(t, []string{siblingSession, topSession}, app.ViewedSessions())

	app.ForgetClient("a")
	require.Equal(t, []string{topSession}, app.ViewedSessions())
}

func TestAppHerdrPanesNameTheViewersPanes(t *testing.T) {
	t.Parallel()
	app := &App{}
	app.SetClientPresence("web", topSession, Presence{Open: true, HerdrPane: "pane-1"})
	require.Equal(t, []string{"pane-1"}, app.HerdrPanes())
}

// capturedLogs sends the default logger to a buffer until the test ends
// and returns what it has logged so far. Its callers can't run in parallel.
func capturedLogs(t *testing.T) func() string {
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
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

// Swaps the default logger, so not parallel.
func TestJobWaker_LogsOnlyAWakeThatFailedUnexpectedly(t *testing.T) {
	tests := map[string]struct {
		err     error
		wantLog bool
	}{
		"woke":                {},
		"session busy":        {err: agent.ErrSessionBusy},
		"another host":        {err: agent.ErrWrongHost},
		"wake not allowed":    {err: agent.ErrWakeNotAllowed},
		"cancelled":           {err: context.Canceled},
		"anything else fails": {err: errors.New("provider down"), wantLog: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			logs := capturedLogs(t)
			f := newWakerFixture(t)
			f.waker.SetComposerState(topSession, true, false, false)
			f.complete("J-top", topSession)
			f.agent.setErr(tc.err)

			tries, _ := f.checkNow(t, topSession)

			require.Equal(t, 1, tries)
			require.Equal(t, tc.wantLog, strings.Contains(logs(), "Failed to wake session"), logs())
		})
	}
}

func TestJobWaker_ALeadsJobNoticeGoesToTheLeadRule(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		host bool
	}{
		"in a chief window": {},
		"on a host":         {host: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWakerFixture(t)
			f.agent.leads = map[string]struct{}{childSession: {}}
			if tc.host {
				f.waker.enableHostWakes(hostDir, func() string { return topSession })
			}
			f.startLoop(t)

			f.complete("J-child", childSession)

			require.Eventually(t, func() bool { return f.agent.leadWakeCount() > 0 }, 5*time.Second, 5*time.Millisecond)
			tries, _ := f.agent.counts()
			require.Zero(t, tries, "a lead's session never gets an ordinary wake")
		})
	}
}

func TestJobWaker_NoLeadRuleWithoutWakes(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.agent.leads = map[string]struct{}{childSession: {}}
	f.waker.enabled.Store(false)
	f.complete("J-child", childSession)

	f.checkNow(t, childSession)

	require.Zero(t, f.agent.leadWakeCount())
}

func TestJobWaker_ALeadIsCheckedAgainWhenItStops(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.agent.leads = map[string]struct{}{childSession: {}}
	f.startLoop(t)

	f.waker.trigger(childSession)
	require.Never(t, func() bool { return f.agent.leadWakeCount() > 0 }, 50*time.Millisecond, 5*time.Millisecond, "no notice, no lead rule")

	f.complete("J-child", childSession)
	require.Eventually(t, func() bool { return f.agent.leadWakeCount() > 0 }, 5*time.Second, 5*time.Millisecond)
	seen := f.agent.leadWakeCount()
	f.waker.trigger(childSession)
	require.Eventually(t, func() bool { return f.agent.leadWakeCount() > seen }, 5*time.Second, 5*time.Millisecond)
}
