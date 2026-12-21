package agent

import (
	"context"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func yieldingRun(t *testing.T, a *admission) (<-chan struct{}, <-chan error) {
	t.Helper()
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.submit(t.Context(), "s", submission{exclusive: true, yields: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}})
		done <- err
	}()
	return entered, done
}

func TestWorkThatYieldsIsCancelledByAPrompt(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered, done := yieldingRun(t, a)
	<-entered

	ran := make(chan struct{})
	_, err := a.submit(t.Context(), "s", submission{prompt: "hello", run: func(context.Context) (*fantasy.AgentResult, error) {
		close(ran)
		return nil, nil
	}})
	require.NoError(t, err)

	require.ErrorIs(t, <-done, context.Canceled)
	<-ran
}

func TestWorkThatYieldsIsCancelledByAWake(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered, done := yieldingRun(t, a)
	<-entered

	_, err := a.claimIdle(t.Context(), "s", func() error { return nil })
	require.ErrorIs(t, err, ErrSessionBusy)

	require.ErrorIs(t, <-done, context.Canceled)
}

func TestOrdinaryWorkDoesNotYield(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.submit(t.Context(), "s", submission{exclusive: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			select {
			case <-release:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}})
		done <- err
	}()
	<-entered
	_, err := a.submit(t.Context(), "s", submission{prompt: "hello", run: func(context.Context) (*fantasy.AgentResult, error) { return nil, nil }})
	require.NoError(t, err)
	_, err = a.claimIdle(t.Context(), "s", func() error { return nil })
	require.ErrorIs(t, err, ErrSessionBusy)
	close(release)
	require.NoError(t, <-done)
}

func TestWorkThatYieldsIsCancelledByAHold(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered, done := yieldingRun(t, a)
	<-entered

	release, err := a.hold(t.Context(), []string{"s"})
	require.NoError(t, err)
	release()

	require.ErrorIs(t, <-done, context.Canceled)
}

func TestAWakeThatWouldBeRefusedDoesNotStopWorkThatYields(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered, done := yieldingRun(t, a)
	<-entered

	_, err := a.claimIdle(t.Context(), "s", func() error { return ErrWakeNotAllowed })
	require.ErrorIs(t, err, ErrWakeNotAllowed, "the refusal's reason reaches the waker")

	select {
	case err := <-done:
		t.Fatalf("the yielding work stopped: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestASecondSummaryDoesNotStopWorkThatYields(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered, done := yieldingRun(t, a)
	<-entered

	_, err := a.submit(t.Context(), "s", submission{exclusive: true, run: func(context.Context) (*fantasy.AgentResult, error) { return nil, nil }})
	require.ErrorIs(t, err, ErrSessionBusy)

	select {
	case err := <-done:
		t.Fatalf("the yielding work stopped: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestOnlyWorkThatDoesNotYieldKeepsAWakeOut(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	require.False(t, a.busyWithWork("s"))
	entered, done := yieldingRun(t, a)
	<-entered
	require.False(t, a.busyWithWork("s"), "a wake gets past its busy pre-check to cancel yielding work")
	release, err := a.hold(t.Context(), []string{"s"})
	require.NoError(t, err)
	release()
	<-done

	started := make(chan struct{})
	finish := make(chan struct{})
	go func() {
		_, _ = a.submit(t.Context(), "s", submission{prompt: "work", run: func(context.Context) (*fantasy.AgentResult, error) {
			close(started)
			<-finish
			return nil, nil
		}})
	}()
	<-started
	require.True(t, a.busyWithWork("s"))
	close(finish)
}

func TestAPromptThatStopsWorkThatYieldsRunsPastAPausedQueue(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	_, err := a.submit(t.Context(), "s", submission{prompt: "old", paused: true, run: func(context.Context) (*fantasy.AgentResult, error) { return nil, nil }})
	require.NoError(t, err)
	entered, done := yieldingRun(t, a)
	<-entered

	ran := make(chan struct{})
	_, err = a.submit(t.Context(), "s", userJob("now", func(context.Context) (*fantasy.AgentResult, error) {
		close(ran)
		return nil, nil
	}))
	require.NoError(t, err)

	require.ErrorIs(t, <-done, context.Canceled)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the prompt waited behind the paused queue")
	}
	require.Equal(t, []string{"old"}, queuedTexts(a, "s"))
}
