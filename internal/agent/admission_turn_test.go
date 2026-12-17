package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

var (
	_ TurnObservable = (*coordinator)(nil)
	_ TurnSubmitter  = (*coordinator)(nil)
)

// turnRecorder records turn events, and busy changes when it observes
// them too, as one sequence of strings.
type turnRecorder struct {
	mu     sync.Mutex
	events []TurnEvent
	seq    []string
}

// observe records turn ends and drops, and starts in the sequence only.
func (r *turnRecorder) observe(a *admission) {
	a.setTurnObserver(func(event TurnEvent) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if event.Started {
			r.seq = append(r.seq, "start "+event.TurnID)
			return
		}
		r.events = append(r.events, event)
		r.seq = append(r.seq, "turn "+event.TurnID)
	})
}

func (r *turnRecorder) observeBusy(a *admission) {
	a.onBusy = func(id string, busy bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.seq = append(r.seq, fmt.Sprintf("busy %s %t", id, busy))
	}
}

func (r *turnRecorder) take() []TurnEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	events := r.events
	r.events = nil
	return events
}

func (r *turnRecorder) sequence() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.seq...)
}

func TestTurnObserverHearsEachTurnOnceWithItsOwnID(t *testing.T) {
	t.Parallel()
	f := newQueueFixture(t)
	var r turnRecorder
	r.observe(f.a)

	// The running turn is t1; the queued prompts are t2 and t3.
	f.queue(t, "a", "b")
	require.Empty(t, r.take())
	items := f.a.queuedItems("s")
	_, err := f.a.removeQueued("s", items[1].ID)
	require.NoError(t, err)
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t3", Dropped: true, Reason: DropRemoved}}, r.take())

	f.finish(t)
	require.Equal(t, []string{"a"}, f.ran())
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t1"}, {SessionID: "s", TurnID: "t2"}}, r.take())
}

func TestTurnObserverHearsAFailedRunsError(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	var r turnRecorder
	r.observe(a)
	boom := errors.New("boom")
	_, err := a.submit(t.Context(), "s", userJob("x", func(context.Context) (*fantasy.AgentResult, error) { return nil, boom }))
	require.ErrorIs(t, err, boom)
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t1", Err: boom}}, r.take())
}

func TestTurnFinishedFollowsTheRunsBusyChange(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	var r turnRecorder
	r.observeBusy(a)
	r.observe(a)
	returned := false
	_, err := a.submit(t.Context(), "s", userJob("x", func(context.Context) (*fantasy.AgentResult, error) {
		returned = true
		return nil, nil
	}))
	require.NoError(t, err)
	require.True(t, returned)
	require.Equal(t, []string{"busy s true", "start t1", "busy s false", "turn t1"}, r.sequence())
}

func TestTurnObserverIgnoresRunsInPlaceUnderTheOwner(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	var r turnRecorder
	r.observe(a)
	_, err := a.submit(t.Context(), "s", userJob("outer", func(ctx context.Context) (*fantasy.AgentResult, error) {
		if _, err := a.submit(ctx, "s", userJob("inner", instantRun("inner"))); err != nil {
			return nil, err
		}
		return a.submitAwait(ctx, "s", submission{silent: true, run: instantRun("awaited")})
	}))
	require.NoError(t, err)
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t1"}}, r.take())
}

func TestTurnObserverHearsQueuedItemsDropped(t *testing.T) {
	t.Parallel()
	f := newQueueFixture(t)
	var r turnRecorder
	r.observe(f.a)
	f.queue(t, "a", "b", "c")
	items := f.a.queuedItems("s")

	_, err := f.a.editQueued("s", items[0].ID)
	require.NoError(t, err)
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t2", Dropped: true, Reason: DropEdited}}, r.take())

	f.a.clear("s")
	require.Equal(t, []TurnEvent{
		{SessionID: "s", TurnID: "t3", Dropped: true, Reason: DropCleared},
		{SessionID: "s", TurnID: "t4", Dropped: true, Reason: DropCleared},
	}, r.take())

	f.queue(t, "d")
	f.a.forget("s")
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t5", Dropped: true, Reason: DropForgotten}}, r.take())
	f.finish(t)
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t1"}}, r.take())
}

func TestTurnObserverHearsAWithdrawnAwait(t *testing.T) {
	t.Parallel()
	f := newQueueFixture(t)
	var r turnRecorder
	r.observe(f.a)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := f.a.submitAwait(ctx, "s", submission{silent: true, run: instantRun("awaited")})
		done <- err
	}()
	require.Eventually(t, func() bool {
		f.a.mu.Lock()
		defer f.a.mu.Unlock()
		return len(f.a.queues["s"]) == 1
	}, time.Second, time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t2", Dropped: true, Reason: DropWithdrawn}}, r.take())
	f.finish(t)
}

func TestSubmitDetachedReportsItsDisposition(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	var r turnRecorder
	r.observe(a)
	entered, release := make(chan struct{}), make(chan struct{})

	ticket, err := a.submitDetached(t.Context(), "s", userJob("first", blockingRun("first", entered, release)))
	require.NoError(t, err)
	require.Equal(t, TurnTicket{TurnID: "t1"}, ticket)
	<-entered

	ticket, err = a.submitDetached(t.Context(), "s", userJob("second", instantRun("second")))
	require.NoError(t, err)
	require.Equal(t, TurnTicket{TurnID: "t2", Queued: true}, ticket)
	require.Equal(t, []string{"second"}, itemTexts(a.queuedItems("s")))

	close(release)
	require.Eventually(t, func() bool { return len(r.sequence()) == 4 }, time.Second, time.Millisecond)
	require.Equal(t, []TurnEvent{{SessionID: "s", TurnID: "t1"}, {SessionID: "s", TurnID: "t2"}}, r.take())
}

func TestSubmitDetachedReportsAFailedRunAsUnwatched(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	failed := make(chan error, 1)
	a.onUnwatchedError = func(_ string, err error) { failed <- err }
	boom := errors.New("boom")
	_, err := a.submitDetached(t.Context(), "s", userJob("x", func(context.Context) (*fantasy.AgentResult, error) { return nil, boom }))
	require.NoError(t, err)
	require.ErrorIs(t, <-failed, boom)
}

func TestSubmitDetachedRefusesExclusiveWorkOnABusySession(t *testing.T) {
	t.Parallel()
	f := newQueueFixture(t)
	_, err := f.a.submitDetached(t.Context(), "s", submission{exclusive: true, run: instantRun("x")})
	require.ErrorIs(t, err, ErrSessionBusy)
	f.finish(t)
}
