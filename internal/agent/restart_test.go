package agent

import (
	"context"
	"os"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

func TestARestartingTurnIsNotReportedAsAFailure(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	events := broker.Subscribe(t.Context())
	c.notify = broker
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, ErrRestarting
	}))

	_, err := c.Run(t.Context(), "s", "hi")
	require.ErrorIs(t, err, ErrRestarting)
	select {
	case ev := <-events:
		t.Fatalf("a restarting turn was reported: %+v", ev.Payload)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestARestartingPromptAdmissionStartedIsNotReported(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	reported := make(chan error, 1)
	a.onUnwatchedError = func(_ string, err error) { reported <- err }
	release := a.reserve([]string{"s"})
	a.mu.Lock()
	a.enqueue("s", userJob("one", func(context.Context) (*fantasy.AgentResult, error) { return nil, ErrRestarting }))
	a.mu.Unlock()
	release()

	require.Eventually(t, func() bool { return queueLen(a, "s") == 0 && !a.busy("s") }, time.Second, time.Millisecond)
	require.Never(t, func() bool { return len(reported) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
}

func TestARestartingUserTurnDoesNotPauseThePromptsBehindIt(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered, finish := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.submit(t.Context(), "s", userJob("first", func(context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			<-finish
			return nil, ErrRestarting
		}))
		done <- err
	}()
	<-entered
	a.startDrain()
	_, err := a.submit(t.Context(), "s", userJob("next", instantRun("next")))
	require.NoError(t, err)

	close(finish)
	require.ErrorIs(t, <-done, ErrRestarting)
	require.False(t, a.paused("s"), "a restart isn't a failure the queue waits on")
}

func TestABackgroundCallStoppedForARestartKeepsItsRowRunning(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, ErrRestarting
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return c.background.count() == 0 }, 5*time.Second, time.Millisecond)

	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallRunning, call.State, "old binaries never see the row leave running")
	require.Empty(t, call.Result)
	require.False(t, store.HasChildResult("msg-1$$call-1"), "nothing delivers a partial result")
}

func TestAdoptionSkipsARunningCallWithAResumeMarker(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	restarts := restart.NewStore(db.New(env.conn))
	self := jobstore.Runner{InstanceID: testInstanceID, PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
	WithRestarts(restarts, self)(c)
	id, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", testInstanceID, os.Getpid())
	require.NoError(t, restarts.SaveMarker(t.Context(), restart.Marker{Owner: self, SessionID: id, CallID: id}))

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Empty(t, results)
	call, err := env.sessions.GetSubagentCall(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallRunning, call.State)
}

func TestAForegroundCallStoppedForARestartIsNotAFailedToolCall(t *testing.T) {
	t.Parallel()
	c, env, parent := newSubagentCallCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, ErrRestarting
	})

	resp, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "restart")
	require.Regexp(t, subagentIDLine, resp.Content)
	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.Zero(t, call.FinishedAt, "the call resumes after the restart")
}
