package workspace

import (
	"context"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
)

// queueCoordinator is a coordinator whose queue holds one paused item.
type queueCoordinator struct {
	agent.Coordinator
	calls []string
	input agent.QueuedInput
}

func (c *queueCoordinator) record(call string) { c.calls = append(c.calls, call) }

func (c *queueCoordinator) RunInput(_ context.Context, _, _ string, input agent.QueuedInput) (*fantasy.AgentResult, error) {
	c.input = input
	return nil, nil
}

func (*queueCoordinator) QueuedItems(string) []agent.QueuedItem {
	return []agent.QueuedItem{{ID: "q1", Input: agent.QueuedInput{Text: "one"}}}
}

func (*queueCoordinator) QueuedItemsBySession() map[string][]agent.QueuedItem {
	return map[string][]agent.QueuedItem{"s": {{ID: "q1"}}}
}

func (*queueCoordinator) QueuedPromptsTotal() int { return 1 }

func (c *queueCoordinator) RemoveQueued(_, id string) (agent.QueuedInput, error) {
	c.record("remove " + id)
	return agent.QueuedInput{Text: "one"}, nil
}

func (c *queueCoordinator) EditQueued(_, id string) (agent.QueuedInput, error) {
	c.record("edit " + id)
	return agent.QueuedInput{Text: "one"}, nil
}

func (c *queueCoordinator) MoveQueued(_, id string, delta int) error {
	c.record("move " + id)
	return nil
}

func (c *queueCoordinator) SetQueuePaused(_ string, paused bool) {
	if paused {
		c.record("pause")
	} else {
		c.record("resume")
	}
}

func (*queueCoordinator) QueuePaused(string) bool { return true }
func (c *queueCoordinator) EndQueueEdit(string)   { c.record("end edit") }
func (c *queueCoordinator) SetQueueDialogOpen(_ string, open bool) {
	if open {
		c.record("dialog open")
	}
}

func TestQueueOperationsWithoutACoordinator(t *testing.T) {
	t.Parallel()
	ws := NewAppWorkspace(&app.App{}, nil)

	require.Error(t, ws.AgentRun(t.Context(), "s", "hi", agent.QueuedInput{Text: "hi"}))
	require.Nil(t, ws.AgentQueuedItems("s"))
	require.Nil(t, ws.AgentQueuedItemsBySession())
	require.Zero(t, ws.AgentQueuedPromptsTotal())
	_, err := ws.AgentRemoveQueued("s", "q1")
	require.ErrorIs(t, err, agent.ErrNotQueued)
	_, err = ws.AgentEditQueued("s", "q1")
	require.ErrorIs(t, err, agent.ErrNotQueued)
	require.ErrorIs(t, ws.AgentMoveQueued("s", "q1", 1), agent.ErrNotQueued)
	require.False(t, ws.AgentQueuePaused("s"))
	ws.AgentSetQueuePaused("s", true)
	ws.AgentEndQueueEdit("s")
	ws.AgentSetQueueDialogOpen("s", true)
}

func TestQueueOperationsPassThrough(t *testing.T) {
	t.Parallel()
	coord := &queueCoordinator{}
	ws := NewAppWorkspace(&app.App{AgentCoordinator: coord}, nil)

	input := agent.QueuedInput{Text: "/cmd args", Skills: []string{"go-style"}}
	require.NoError(t, ws.AgentRun(t.Context(), "s", "rendered", input))
	require.Equal(t, input, coord.input)
	require.Equal(t, []agent.QueuedItem{{ID: "q1", Input: agent.QueuedInput{Text: "one"}}}, ws.AgentQueuedItems("s"))
	require.Equal(t, map[string][]agent.QueuedItem{"s": {{ID: "q1"}}}, ws.AgentQueuedItemsBySession())
	require.Equal(t, 1, ws.AgentQueuedPromptsTotal())
	got, err := ws.AgentRemoveQueued("s", "q1")
	require.NoError(t, err)
	require.Equal(t, "one", got.Text)
	got, err = ws.AgentEditQueued("s", "q1")
	require.NoError(t, err)
	require.Equal(t, "one", got.Text)
	require.NoError(t, ws.AgentMoveQueued("s", "q1", -1))
	ws.AgentSetQueuePaused("s", true)
	ws.AgentSetQueuePaused("s", false)
	require.True(t, ws.AgentQueuePaused("s"))
	ws.AgentEndQueueEdit("s")
	ws.AgentSetQueueDialogOpen("s", true)
	require.Equal(t, []string{"remove q1", "edit q1", "move q1", "pause", "resume", "end edit", "dialog open"}, coord.calls)
}
