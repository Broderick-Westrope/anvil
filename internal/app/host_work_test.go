package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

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

type chiefSessions struct {
	session.Service
	leads        []session.ChiefLead
	questions    []session.LeadQuestion
	leadsErr     error
	questionsErr error
}

func (s chiefSessions) ChiefLeads(context.Context, string, bool) ([]session.ChiefLead, error) {
	return s.leads, s.leadsErr
}

func (s chiefSessions) ListOpenQuestions(context.Context, string) ([]session.LeadQuestion, error) {
	return s.questions, s.questionsErr
}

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
		"chief leads it can't read": func(_ *testing.T, app *App, f *wakerFixture) {
			f.waker.enableHostWakes(hostDir, func() string { return topSession })
			app.Sessions = chiefSessions{leadsErr: errors.New("database is locked")}
		},
		"chief questions it can't read": func(_ *testing.T, app *App, f *wakerFixture) {
			f.waker.enableHostWakes(hostDir, func() string { return topSession })
			app.Sessions = chiefSessions{questionsErr: errors.New("database is locked")}
		},
		"a waking event after one the host skips": func(_ *testing.T, _ *App, f *wakerFixture) {
			f.waker.enabled.Store(false)
			f.complete("J-elsewhere", elsewhereSession)
			f.complete("J-top", topSession)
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

func TestTheChiefsOpenAsksKeepItsHostUp(t *testing.T) {
	t.Parallel()
	app, f := quietHost(t)
	f.waker.enableHostWakes(hostDir, func() string { return topSession })
	app.Sessions = chiefSessions{questions: []session.LeadQuestion{{ID: 1, LeadSessionID: topSession, ChiefSessionID: topSession}}}

	require.True(t, app.hasWork(t.Context(), shell.NewBackgroundShellManager()))
}

func TestAQuietHostIsNotBusyForARestart(t *testing.T) {
	t.Parallel()
	app, _ := quietHost(t)

	require.False(t, app.BusyForRestart())
}

func TestEachKindOfWorkMakesAHostBusyForARestart(t *testing.T) {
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
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, _ := quietHost(t)
			mgr := shell.NewBackgroundShellManager()
			setup(t, app, mgr)

			require.True(t, app.BusyForRestart())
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

func TestAQuietChiefHostHasNoWork(t *testing.T) {
	t.Parallel()
	app, f := quietHost(t)
	f.waker.enableHostWakes(hostDir, func() string { return topSession })

	require.False(t, app.hasWork(t.Context(), shell.NewBackgroundShellManager()))
}

func TestAWakingEventNothingWouldWakeForDoesNotKeepAHostUp(t *testing.T) {
	t.Parallel()
	tests := map[string]func(f *wakerFixture){
		"no agent to wake": func(f *wakerFixture) {
			f.waker.setAgent(nil)
			f.complete("J-top", topSession)
		},
		"a subagent's event": func(f *wakerFixture) {
			f.complete("J-child", childSession)
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, f := quietHost(t)
			f.waker.enabled.Store(false)
			setup(f)

			require.False(t, app.hasWork(t.Context(), shell.NewBackgroundShellManager()))
		})
	}
}

type rootLookup struct {
	session.Service
	sessions fakeSessions
}

func (r rootLookup) Get(ctx context.Context, id string) (session.Session, error) {
	return r.sessions.Get(ctx, id)
}

func TestSessionRootFindsTheTopOfASessionsTree(t *testing.T) {
	t.Parallel()
	app := &App{Sessions: rootLookup{sessions: fakeSessions{
		topSession:   {ID: topSession},
		childSession: {ID: childSession, ParentSessionID: topSession},
	}}}

	require.Equal(t, topSession, app.SessionRoot(t.Context(), childSession))
	require.Equal(t, topSession, app.SessionRoot(t.Context(), topSession))
	require.Empty(t, app.SessionRoot(t.Context(), "unknown"), "a session it can't read has no root")
}
