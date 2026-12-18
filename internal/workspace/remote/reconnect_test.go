package remote_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

func connected(t *testing.T, msgs <-chan tea.Msg) {
	t.Helper()
	select {
	case <-msgs:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never connected")
	}
}

// reconnected waits until the stream says it is back, which it says once
// it has claimed its presence and holds again.
func reconnected(t *testing.T, msgs <-chan tea.Msg) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-msgs:
			if c, ok := m.(remote.HostConnection); ok && c.State == remote.HostReconnected {
				return
			}
		case <-deadline:
			t.Fatal("the stream never reconnected")
		}
	}
}

func TestPresenceIsSentAgainWhenTheStreamReconnects(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	connected(t, stream(t, w))
	w.SetComposerState("s", true, true, false)

	f.dropStreams()

	require.Eventually(t, func() bool { return len(f.callsTo("client.presence")) == 2 }, 5*time.Second, 10*time.Millisecond)
	calls := f.callsTo("client.presence")
	require.Equal(t, calls[0], calls[1])
	for _, key := range []string{"session_id", "open", "has_draft", "navigating"} {
		require.Equal(t, map[string]any{"session_id": "s", "open": true, "has_draft": true, "navigating": false}[key], calls[1][key], key)
	}
}

func TestAnOpenQueueDialogHoldsTheQueueAgainWhenTheStreamReconnects(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	w := attach(t, f)
	msgs := stream(t, w)
	connected(t, msgs)
	w.AgentSetQueueDialogOpen("s", true)
	f.result("queue.hold", map[string]any{"hold_id": "h2"})

	f.dropStreams()

	reconnected(t, msgs)
	require.Len(t, f.callsTo("queue.hold"), 2)
	require.Equal(t, map[string]any{"session_id": "s"}, f.callsTo("queue.hold")[1])
	w.AgentSetQueueDialogOpen("s", false)
	require.Equal(t, []map[string]any{{"hold_id": "h2"}}, f.callsTo("queue.release"))
}

func TestEveryOpenQueueDialogHoldsTheQueueAgainWhenTheStreamReconnects(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	w := attach(t, f)
	msgs := stream(t, w)
	connected(t, msgs)
	w.AgentSetQueueDialogOpen("s1", true)
	w.AgentSetQueueDialogOpen("s2", true)

	f.dropStreams()

	reconnected(t, msgs)
	require.Equal(t, []map[string]any{{"session_id": "s1"}, {"session_id": "s2"}}, f.callsTo("queue.hold")[2:])
}

func TestAFailedReleaseOfAStaleReholdIsLogged(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.hold", map[string]any{"hold_id": unique(t)})
	w := attach(t, f)
	msgs := stream(t, w)
	connected(t, msgs)
	w.AgentSetQueueDialogOpen("s", true)
	stale := unique(t)
	f.result("queue.hold", map[string]any{"hold_id": stale})
	f.delay("queue.hold", 300*time.Millisecond)
	f.fail("queue.release", "down")

	f.dropStreams()
	require.Eventually(t, func() bool { return len(f.callsTo("queue.hold")) == 2 }, 5*time.Second, 10*time.Millisecond)
	w.AgentSetQueueDialogOpen("s", false)
	reconnected(t, msgs)

	require.Equal(t, []string{"Failed to release an attached queue hold"}, warnings("hold", stale))
}

func TestAQueueEditHoldsTheQueueAgainWhenTheStreamReconnects(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.edit", map[string]any{"input": api.QueuedInput{Text: "draft"}, "hold_id": "h1"})
	f.result("queue.hold", map[string]any{"hold_id": "h2"})
	w := attach(t, f)
	connected(t, stream(t, w))
	_, err := w.AgentEditQueued("s", "q1")
	require.NoError(t, err)

	f.dropStreams()

	require.Eventually(t, func() bool { return len(f.callsTo("queue.hold")) == 1 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, map[string]any{"session_id": "s"}, f.callsTo("queue.hold")[0])
	w.AgentEndQueueEdit("s")
	require.Equal(t, []map[string]any{{"hold_id": "h2"}}, f.callsTo("queue.release"))
}

func TestAHoldReleasedWhileItsReholdIsInFlightIsReleasedAgain(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	w := attach(t, f)
	connected(t, stream(t, w))
	w.AgentSetQueueDialogOpen("s", true)
	f.result("queue.hold", map[string]any{"hold_id": "h2"})
	f.delay("queue.hold", 300*time.Millisecond)

	f.dropStreams()
	require.Eventually(t, func() bool { return len(f.callsTo("queue.hold")) == 2 }, 5*time.Second, 10*time.Millisecond)
	w.AgentSetQueueDialogOpen("s", false)

	require.Eventually(t, func() bool { return len(f.callsTo("queue.release")) == 2 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, []map[string]any{{"hold_id": "h1"}, {"hold_id": "h2"}}, f.callsTo("queue.release"))
}

func TestReleasingAStaleReholdDoesNotStallTheStream(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	w := attach(t, f)
	msgs := stream(t, w)
	connected(t, msgs)
	w.AgentSetQueueDialogOpen("s", true)
	f.result("queue.hold", map[string]any{"hold_id": "h2"})
	f.delay("queue.hold", 300*time.Millisecond)
	f.respondAt("queue.release", "e.99", nil)

	dropped := time.Now()
	f.dropStreams()
	require.Eventually(t, func() bool { return len(f.callsTo("queue.hold")) == 2 }, 5*time.Second, 10*time.Millisecond)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		w.AgentSetQueueDialogOpen("s", false)
	}()

	for {
		select {
		case m := <-msgs:
			if c, ok := m.(remote.HostConnection); ok && c.State == remote.HostReconnected {
				require.Less(t, time.Since(dropped), 1500*time.Millisecond)
				<-closed
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the stream never reconnected")
		}
	}
}

func TestAFailedReholdIsLoggedAndTheOthersStillTried(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	first := unique(t)
	second := unique(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	w := attach(t, f)
	connected(t, stream(t, w))
	w.AgentSetQueueDialogOpen(first, true)
	w.AgentSetQueueDialogOpen(second, true)
	f.fail("queue.hold", "down")

	f.dropStreams()

	require.Eventually(t, func() bool { return len(warnings("session", second)) == 1 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, []string{"Failed to hold the attached queue again"}, warnings("session", first))
	require.Equal(t, []string{"Failed to hold the attached queue again"}, warnings("session", second))
}

func deadSocket(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "gone.sock")
}

func TestTheStreamBacksOffFrom250msTo5sUntilItReconnects(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	waits := remote.RecordWaits(w)
	dead := deadSocket(t)
	var located atomic.Int32
	w.SetLocator(func(context.Context) (string, error) {
		if located.Add(1) <= 7 {
			return dead, nil
		}
		return f.socket, nil
	})
	connected(t, stream(t, w))

	f.dropStreams()
	require.Eventually(t, func() bool { return located.Load() == 8 }, 5*time.Second, 10*time.Millisecond)
	settle(t, w)
	f.dropStreams()

	ms := time.Millisecond
	want := []time.Duration{250 * ms, 500 * ms, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second, 5 * time.Second, 250 * ms}
	require.Eventually(t, func() bool { return len(waits()) == len(want) }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, want, waits())
}

func TestTheStreamReconnectsToTheSocketTheLocatorReturns(t *testing.T) {
	t.Parallel()
	before := newFakeServer(t)
	after := newFakeServer(t)
	w := attach(t, before)
	w.SetLocator(func(context.Context) (string, error) { return after.socket, nil })
	connected(t, stream(t, w))

	before.dropStreams()
	after.publish(t, api.SessionScope("b"), api.EventSessionBusy, api.SessionBusy{SessionID: "b", Busy: true})

	require.Eventually(t, func() bool { return w.AgentIsSessionBusy("b") }, 5*time.Second, 10*time.Millisecond)
	settle(t, w)
	require.Len(t, after.callsTo("session.rename"), 1)
	require.Empty(t, before.callsTo("session.rename"))
}

func connections(msgs []tea.Msg) []remote.HostConnection {
	var out []remote.HostConnection
	for _, m := range msgs {
		if c, ok := m.(remote.HostConnection); ok {
			out = append(out, c)
		}
	}
	return out
}

func TestTheStreamTellsTheTUIWhenTheHostGoesAndComesBack(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	remote.RecordWaits(w)
	msgs := stream(t, w)
	connected(t, msgs)
	var got []tea.Msg

	f.dropStreams()

	require.Eventually(t, func() bool {
		got = append(got, drain(msgs)...)
		return len(connections(got)) == 2
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, []remote.HostConnection{{State: remote.HostLost}, {State: remote.HostReconnected}}, connections(got))
}

func TestALocatorThatFailsIsReportedAndRetriedSlowly(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	waits := remote.RecordWaits(w)
	refused := errors.New("the host keeps crashing")
	var located atomic.Int32
	w.SetLocator(func(context.Context) (string, error) {
		if located.Add(1) == 1 {
			return "", refused
		}
		return f.socket, nil
	})
	msgs := stream(t, w)
	connected(t, msgs)
	var got []tea.Msg

	f.dropStreams()

	require.Eventually(t, func() bool {
		got = append(got, drain(msgs)...)
		return len(connections(got)) == 3
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, []remote.HostConnection{
		{State: remote.HostLost}, {State: remote.HostUnreachable, Err: refused}, {State: remote.HostReconnected},
	}, connections(got))
	require.Equal(t, []time.Duration{250 * time.Millisecond, 30 * time.Second}, waits())
}

func TestAnUnreachableHostIsRetriedSlowlyUntilTheStreamIsBack(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	waits := remote.RecordWaits(w)
	dead := deadSocket(t)
	var located atomic.Int32
	w.SetLocator(func(context.Context) (string, error) {
		switch located.Add(1) {
		case 1:
			return "", errors.New("the host keeps crashing")
		case 2, 3:
			return dead, nil
		}
		return f.socket, nil
	})
	connected(t, stream(t, w))

	f.dropStreams()

	want := []time.Duration{250 * time.Millisecond, 30 * time.Second, 30 * time.Second, 30 * time.Second}
	require.Eventually(t, func() bool { return len(waits()) == len(want) }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, want, waits())
}
