package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

// workingCoordinator is a coordinator with the in-memory work it reports.
type workingCoordinator struct {
	agent.Coordinator
	busy   bool
	tasks  []agent.BackgroundTask
	claims []string
}

func (c workingCoordinator) IsBusy() bool { return c.busy }

func (c workingCoordinator) RunningBackgroundTasks(string) []agent.BackgroundTask { return c.tasks }

func (workingCoordinator) SetClaimObserver(func()) {}

func (c workingCoordinator) ClaimedSessions() []string { return c.claims }

// chiefSessions is the chief's leads and questions.
type chiefSessions struct {
	session.Service
	leads     []session.ChiefLead
	questions []session.LeadQuestion
}

func (s chiefSessions) ChiefLeads(context.Context, string, bool) ([]session.ChiefLead, error) {
	return s.leads, nil
}

func (s chiefSessions) ListOpenQuestions(context.Context, string) ([]session.LeadQuestion, error) {
	return s.questions, nil
}

// quietHost is an App with no work: an idle coordinator, no prompt, no
// shell job and no notice, in a plain host.
func quietHost(t *testing.T) (*App, *wakerFixture) {
	t.Helper()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, noChief)
	return &App{
		AgentCoordinator: workingCoordinator{},
		Permissions:      permission.NewPermissionService(t.TempDir(), config.YoloOff, nil, nil),
		Sessions:         chiefSessions{},
		jobWaker:         f.waker,
	}, f
}

func runningJob(t *testing.T, mgr *shell.BackgroundShellManager) string {
	t.Helper()
	bs, err := mgr.Start(context.Background(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = mgr.Kill(bs.ID()) })
	id, err := mgr.Publish(t.Context(), bs.ID(), shell.PublishOptions{SessionID: topSession, Origin: shell.OriginExplicit})
	require.NoError(t, err)
	return id
}

func TestAQuietHostHasNoWork(t *testing.T) {
	t.Parallel()
	app, _ := quietHost(t)

	require.False(t, app.hasWork(t.Context(), shell.NewBackgroundShellManager()))
}

func TestEachKindOfWorkKeepsAHostUp(t *testing.T) {
	t.Parallel()
	tests := map[string]func(t *testing.T, app *App, f *wakerFixture){
		"a running turn": func(_ *testing.T, app *App, _ *wakerFixture) {
			app.AgentCoordinator = workingCoordinator{busy: true}
		},
		"a runner claim": func(_ *testing.T, app *App, _ *wakerFixture) {
			app.AgentCoordinator = workingCoordinator{claims: []string{topSession}}
		},
		"a running background call": func(_ *testing.T, app *App, _ *wakerFixture) {
			app.AgentCoordinator = workingCoordinator{tasks: []agent.BackgroundTask{{CallID: "c1"}}}
		},
		"a pending prompt": func(t *testing.T, app *App, _ *wakerFixture) {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			go func() {
				_, _ = app.Permissions.Request(ctx, permission.CreatePermissionRequest{
					SessionID: topSession, ToolCallID: "call-1", ToolName: "bash", Action: "execute", Input: "rm -rf build", Path: "/tmp",
				})
			}()
			require.Eventually(t, func() bool {
				_, ok := app.Permissions.PendingRequest()
				return ok
			}, 5*time.Second, 5*time.Millisecond)
		},
		"a waking event the host would wake": func(_ *testing.T, _ *App, f *wakerFixture) {
			f.waker.enabled.Store(false)
			f.complete("J-top", topSession)
		},
		"an open lead in the chief host": func(_ *testing.T, app *App, f *wakerFixture) {
			f.waker.enableHostWakes(hostDir, func() string { return topSession })
			app.Sessions = chiefSessions{leads: []session.ChiefLead{{SessionID: "lead"}}}
		},
		"an open question in the chief host": func(_ *testing.T, app *App, f *wakerFixture) {
			f.waker.enableHostWakes(hostDir, func() string { return topSession })
			app.Sessions = chiefSessions{questions: []session.LeadQuestion{{ID: 1}}}
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, f := quietHost(t)
			setup(t, app, f)

			require.True(t, app.hasWork(t.Context(), shell.NewBackgroundShellManager()))
		})
	}
}

func TestAShellJobKeepsAHostUpOnlyOnceKept(t *testing.T) {
	t.Parallel()
	app, _ := quietHost(t)
	mgr := shell.NewBackgroundShellManager()
	id := runningJob(t, mgr)
	require.False(t, app.hasWork(t.Context(), mgr), "a job nobody chose to keep ends with the idle stop")

	app.KeepJobs([]string{id})

	require.True(t, app.hasWork(t.Context(), mgr))
}

func TestAWakingEventOfAnotherDirectoryDoesNotKeepAHostUp(t *testing.T) {
	t.Parallel()
	app, f := quietHost(t)
	f.complete("J-elsewhere", elsewhereSession)

	require.False(t, app.hasWork(t.Context(), shell.NewBackgroundShellManager()))
}

func TestOpenLeadsKeepOnlyTheChiefHostUp(t *testing.T) {
	t.Parallel()
	app, _ := quietHost(t)
	app.Sessions = chiefSessions{leads: []session.ChiefLead{{SessionID: "lead"}}}

	require.False(t, app.hasWork(t.Context(), shell.NewBackgroundShellManager()))
}

func TestAQuietHostIsNotBusyForARestart(t *testing.T) {
	t.Parallel()
	app, _ := quietHost(t)

	require.False(t, app.busyForRestart(shell.NewBackgroundShellManager()))
}

func TestEachKindOfWorkHoldsAnAutomaticRestart(t *testing.T) {
	t.Parallel()
	tests := map[string]func(t *testing.T, app *App, mgr *shell.BackgroundShellManager){
		"a running turn": func(_ *testing.T, app *App, _ *shell.BackgroundShellManager) {
			app.AgentCoordinator = workingCoordinator{busy: true}
		},
		"a runner claim": func(_ *testing.T, app *App, _ *shell.BackgroundShellManager) {
			app.AgentCoordinator = workingCoordinator{claims: []string{topSession}}
		},
		"a running background call": func(_ *testing.T, app *App, _ *shell.BackgroundShellManager) {
			app.AgentCoordinator = workingCoordinator{tasks: []agent.BackgroundTask{{CallID: "c1"}}}
		},
		"a pending prompt": func(t *testing.T, app *App, _ *shell.BackgroundShellManager) {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			go func() {
				_, _ = app.Permissions.Request(ctx, permission.CreatePermissionRequest{
					SessionID: topSession, ToolCallID: "call-1", ToolName: "bash", Action: "execute", Input: "rm -rf build", Path: "/tmp",
				})
			}()
			require.Eventually(t, func() bool {
				_, ok := app.Permissions.PendingRequest()
				return ok
			}, 5*time.Second, 5*time.Millisecond)
		},
		"a shell job nobody kept": func(t *testing.T, _ *App, mgr *shell.BackgroundShellManager) {
			runningJob(t, mgr)
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, _ := quietHost(t)
			mgr := shell.NewBackgroundShellManager()
			setup(t, app, mgr)

			require.True(t, app.busyForRestart(mgr))
		})
	}
}

func TestAWakingEventTheAgentWontWakeForDoesNotKeepAHostUp(t *testing.T) {
	t.Parallel()
	app, f := quietHost(t)
	f.waker.enabled.Store(false)
	f.agent.mu.Lock()
	f.agent.refuse = true
	f.agent.mu.Unlock()

	f.complete("J-top", topSession)

	require.False(t, app.hasWork(t.Context(), shell.NewBackgroundShellManager()), "a cancelled or capped session's notice waits for its user")
}
