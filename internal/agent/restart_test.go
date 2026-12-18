package agent

import (
	"context"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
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
