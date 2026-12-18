package apiserver_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

func runningChild(t *testing.T, h *harness, w *remote.Workspace) string {
	t.Helper()
	parent, err := w.CreateSession(t.Context(), "parent")
	require.NoError(t, err)
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.f.Provider.Enqueue(
		branchfixture.Response{ToolName: "task", ToolInput: `{"subagent_type":"reviewer","prompt":"go","description":"go"}`},
		branchfixture.Response{Text: "child", Started: started, Release: release},
		branchfixtureText("parent done"),
	)
	go func() {
		_ = w.AgentRun(context.Background(), parent.ID, "delegate", agent.QueuedInput{Text: "delegate"})
	}()
	<-started
	var child string
	require.NoError(t, h.f.Conn.QueryRowContext(t.Context(), "SELECT id FROM sessions WHERE parent_session_id = ?", parent.ID).Scan(&child))
	return child
}

func TestAttachedSubagentSteersAndCancel(t *testing.T) {
	h := serve(t, branchfixture.New(t, branchfixture.WithAgents("reviewer")))
	w := attachLive(t, h)
	child := runningChild(t, h, w)

	require.NoError(t, w.AgentSteerSubagent(child, "look at main", false))
	pending := h.f.Workspace.AgentSubagentQueuedMessages(child)
	require.Len(t, pending, 1)
	text, err := w.AgentTakeBackSubagentSteer(child, pending[0].ID)
	require.NoError(t, err)
	require.Equal(t, "look at main", text)
	_, err = w.AgentTakeBackSubagentSteer(child, pending[0].ID)
	require.ErrorIs(t, err, agent.ErrSteerDelivered)

	require.NoError(t, w.AgentSteerSubagent(child, "drop me", false))
	pending = h.f.Workspace.AgentSubagentQueuedMessages(child)
	require.Len(t, pending, 1)
	require.NoError(t, w.AgentRemoveSubagentSteer(child, pending[0].ID))
	require.Empty(t, h.f.Workspace.AgentSubagentQueuedMessages(child))

	call, err := w.GetSubagentCall(t.Context(), child)
	require.NoError(t, err)
	require.Equal(t, child, call.SessionID)
	require.Equal(t, session.SubagentCallNew, call.Kind)
	want, err := h.f.Workspace.GetSubagentCall(t.Context(), child)
	require.NoError(t, err)
	require.Equal(t, want, call)
	_, err = w.GetSubagentCall(t.Context(), "no-such-call")
	require.ErrorIs(t, err, sql.ErrNoRows)

	require.True(t, w.AgentCancelSubagent(child))
	require.False(t, w.AgentCancelSubagent("no-such-child"))
}
