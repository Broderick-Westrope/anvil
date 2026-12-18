package remote_test

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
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
