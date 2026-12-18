package remote_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

func TestAQueueEditHoldsTheQueueUntilItEnds(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.edit", map[string]any{"input": api.QueuedInput{Text: "draft"}, "hold_id": "h1"})
	w := attach(t, f)

	w.AgentEndQueueEdit("s")
	require.Empty(t, f.callsTo("queue.release"))

	in, err := w.AgentEditQueued("s", "q1")
	require.NoError(t, err)
	require.Equal(t, "draft", in.Text)
	require.Empty(t, f.callsTo("queue.release"))

	w.AgentEndQueueEdit("s")
	require.Equal(t, []map[string]any{{"hold_id": "h1"}}, f.callsTo("queue.release"))
}

func TestAFailedQueueEditTakesNothing(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.edit", map[string]any{"input": api.QueuedInput{Text: "draft"}, "hold_id": "h1"})
	f.fail("queue.edit", "sent")
	w := attach(t, f)

	in, err := w.AgentEditQueued("s", "q1")

	require.ErrorContains(t, err, "sent")
	require.Empty(t, in.Text)
	w.AgentEndQueueEdit("s")
	require.Empty(t, f.callsTo("queue.release"))
}

func TestAnOpenQueueDialogHoldsTheQueueUntilItCloses(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	hold := unique(t)
	f.result("queue.hold", map[string]any{"hold_id": hold})
	w := attach(t, f)

	w.AgentSetQueueDialogOpen("s", true)
	require.Empty(t, f.callsTo("queue.release"))
	w.AgentSetQueueDialogOpen("s", false)

	require.Equal(t, []map[string]any{{"hold_id": hold}}, f.callsTo("queue.release"))
	require.Empty(t, warnings("hold", hold))
}

func TestAFailedHoldReleaseIsLogged(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	hold := unique(t)
	f.result("queue.hold", map[string]any{"hold_id": hold})
	f.fail("queue.release", "down")
	w := attach(t, f)

	w.AgentSetQueueDialogOpen("s", true)
	w.AgentSetQueueDialogOpen("s", false)

	require.Equal(t, []string{"Failed to release an attached queue hold"}, warnings("hold", hold))
}

func TestAFailedQueueHoldHoldsNothing(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	f.fail("queue.hold", "down")
	w := attach(t, f)

	w.AgentSetQueueDialogOpen("s", true)
	w.AgentSetQueueDialogOpen("s", false)

	require.Empty(t, f.callsTo("queue.release"))
}
