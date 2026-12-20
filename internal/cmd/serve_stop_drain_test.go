//go:build !windows

package cmd

import (
	"context"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
)

const stopTodos = `{"todos":[{"content":"Fix it","status":"in_progress","active_form":"Fixing it"}]}`

func drainingHost(t *testing.T) (loop hostLoop, events *pendingEvents, execs *int, dataDir string, f *branchfixture.Fixture, finishTurn func()) {
	t.Helper()
	self := jobstore.Runner{InstanceID: "inst-serve-stop", PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
	f = branchfixture.New(t, branchfixture.WithRestarts(self))
	sess, err := f.Workspace.CreateSession(f.Context, "parent")
	require.NoError(t, err)
	require.NoError(t, f.Sessions.Rename(f.Context, sess.ID, "parent", true))
	started, release := make(chan struct{}), make(chan struct{})
	finishTurn = sync.OnceFunc(func() { close(release) })
	t.Cleanup(finishTurn)
	f.Provider.Enqueue(branchfixture.Response{ToolName: "todos", ToolInput: stopTodos, Started: started, Release: release})
	_, err = f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sess.ID, "plan it", agent.QueuedInput{Text: "plan it"})
	require.NoError(t, err)
	<-started

	a := f.Workspace.App()
	dataDir = t.TempDir()
	srv := apiserver.New(f.Context, f.Workspace, "test-build")
	r := &hostRestart{
		ctx:        f.Context,
		key:        hosts.Key("/bin/anvil", "", ""),
		instanceID: self.InstanceID,
		executable: func() (string, error) { return "/bin/anvil", nil },
		buildID:    func(string) (string, error) { return "b2", nil },
		preflight:  func(context.Context, string, string, string) (string, error) { return "v2", nil },
		canHost:    func(context.Context, string) error { return nil },
		schema:     a.RepairSchema,
		drain: func(ctx context.Context) error {
			return a.Drain(ctx, 2*time.Minute, agent.DrainOptions{})
		},
		resume: a.ResumeAfterRestart,
		ready:  make(chan restartTarget, 1),
	}
	t.Cleanup(shell.GetBackgroundShellManager().EndRestart)
	l, err := srv.ListenHost(dataDir, apiserver.HostOptions{Key: "k1", Reload: r.start})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.StopServing() })
	r.setState = l.SetState
	require.NoError(t, r.start(f.Context))
	require.Eventually(t, func() bool {
		ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
		return err == nil && ep.State == api.HostRestarting
	}, 5*time.Second, 10*time.Millisecond)

	events = newPendingEvents()
	events.ready = r.ready
	n := 0
	loop = hostLoop{
		events:  events.events(f.Context),
		restart: r,
		l:       l,
		app:     a,
		dir:     "/work",
		drainFor: func(reason hosts.StopReason) hostDrain {
			d := drainFor(reason)
			if reason == hosts.StopSignal {
				d.deadline = 200 * time.Millisecond
			}
			return d
		},
		exec: func(restartTarget) error { n++; return nil },
	}
	return loop, events, &n, dataDir, f, finishTurn
}

func TestAStopDuringARestartDrainEndsTheHostWithoutExec(t *testing.T) {
	tests := map[string]struct {
		fire     func(p *pendingEvents)
		turnEnds bool
	}{
		"SIGTERM":       {fire: func(p *pendingEvents) { p.signals <- syscall.SIGTERM }},
		"instance.stop": {fire: func(p *pendingEvents) { p.asked <- struct{}{} }, turnEnds: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			loop, events, execs, dataDir, f, finishTurn := drainingHost(t)
			done := make(chan error, 1)

			tc.fire(events)
			go func() { done <- loop.run() }()
			if tc.turnEnds {
				require.Eventually(t, func() bool {
					ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
					return err == nil && ep.State == api.HostStopping
				}, 5*time.Second, 10*time.Millisecond, "the stop is under way before the turn ends")
				finishTurn()
			}

			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(10 * time.Second):
				t.Fatal("the host didn't stop well inside the restart's two-minute drain")
			}
			require.Zero(t, *execs, "a stopped host never execs")
			ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
			require.NoError(t, err)
			require.Equal(t, api.HostStopping, ep.State)
			markers, err := restart.NewStore(f.Queries).Markers(f.Context, "inst-serve-stop")
			require.NoError(t, err)
			require.Len(t, markers, 1, "one drain, one marker")
		})
	}
}
