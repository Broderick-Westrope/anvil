package agent

import (
	"context"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestDrainQueuesATopLevelSubmitOnAnIdleSession(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	a.startDrain()

	ticket, err := a.submitDetached(t.Context(), "s", submission{prompt: "during drain", run: func(context.Context) (*fantasy.AgentResult, error) {
		t.Error("a submission ran during the drain")
		return nil, nil
	}})
	require.NoError(t, err)
	require.True(t, ticket.Queued)
	require.Equal(t, []string{"during drain"}, queuedTexts(a, "s"))
	require.False(t, a.busy("s"))
}

func TestDrainKeepsQueuedWorkFromStartingWhenARunEnds(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered, finish := make(chan struct{}), make(chan struct{})
	go func() {
		_, _ = a.submit(t.Context(), "s", submission{prompt: "first", run: blockingRun("A", entered, finish)})
	}()
	<-entered
	_, err := a.submit(t.Context(), "s", submission{prompt: "next", run: func(context.Context) (*fantasy.AgentResult, error) {
		t.Error("queued work started during the drain")
		return nil, nil
	}})
	require.NoError(t, err)

	a.startDrain()
	close(finish)
	require.Eventually(t, func() bool { return !a.busy("s") }, time.Second, time.Millisecond)
	require.Never(t, func() bool { return a.busy("s") }, 20*time.Millisecond, time.Millisecond)
	require.Equal(t, []string{"next"}, queuedTexts(a, "s"))
}

func TestDrainLetsAnAwaitedChildRun(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	a.startDrain()

	_, err := a.submitAwait(t.Context(), "child", submission{prompt: "child", run: func(context.Context) (*fantasy.AgentResult, error) {
		return nil, nil
	}})
	require.NoError(t, err)
}

func TestDrainRefusesToClaimAWake(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	a.startDrain()

	_, err := a.claimIdle(t.Context(), "s", func() error { return nil })
	require.ErrorIs(t, err, ErrSessionBusy)
}
