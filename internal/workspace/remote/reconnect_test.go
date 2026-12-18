package remote_test

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// connected waits until w's stream has delivered its first event.
func connected(t *testing.T, msgs <-chan tea.Msg) {
	t.Helper()
	select {
	case <-msgs:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never connected")
	}
}

func TestPresenceIsSentAgainWhenTheStreamReconnects(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	connected(t, stream(t, w))
	w.SetComposerState("s", true, true, false)

	f.dropStreams()

	want := map[string]any{"session_id": "s", "open": true, "has_draft": true, "navigating": false}
	require.Eventually(t, func() bool { return len(f.callsTo("client.presence")) == 2 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, []map[string]any{want, want}, f.callsTo("client.presence"))
}

func TestAnOpenQueueDialogHoldsTheQueueAgainWhenTheStreamReconnects(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	w := attach(t, f)
	connected(t, stream(t, w))
	w.AgentSetQueueDialogOpen("s", true)
	f.result("queue.hold", map[string]any{"hold_id": "h2"})

	f.dropStreams()

	require.Eventually(t, func() bool { return len(f.callsTo("queue.hold")) == 2 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, map[string]any{"session_id": "s"}, f.callsTo("queue.hold")[1])
	w.AgentSetQueueDialogOpen("s", false)
	require.Equal(t, []map[string]any{{"hold_id": "h2"}}, f.callsTo("queue.release"))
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

func TestAFailedReholdIsLogged(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	session := unique(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	w := attach(t, f)
	connected(t, stream(t, w))
	w.AgentSetQueueDialogOpen(session, true)
	f.fail("queue.hold", "down")

	f.dropStreams()

	require.Eventually(t, func() bool { return len(warnings("session", session)) == 1 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, []string{"Failed to hold the attached queue again"}, warnings("session", session))
}
