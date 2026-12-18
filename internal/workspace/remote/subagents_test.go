package remote_test

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

func TestCancelSubagentIsTheServersAnswer(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent.cancel", map[string]any{"cancelled": true})

	require.True(t, attach(t, f).AgentCancelSubagent("child"))
}

func TestCancelSubagentIsFalseWhenTheCallFails(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent.cancel", map[string]any{"cancelled": true})
	f.fail("subagent.cancel", "down")

	require.False(t, attach(t, f).AgentCancelSubagent("child"))
}

func TestGetSubagentCallReadsTheStoredCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent_call.get", api.StoredSubagentCall{ID: "c", CreatedAt: 3000})

	got, err := attach(t, f).GetSubagentCall(t.Context(), "c")

	require.NoError(t, err)
	require.Equal(t, session.SubagentCall{ID: "c", CreatedAt: 3}, got)
}

func TestGetSubagentCallOfAnUnknownCallIsNoRows(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.mu.Lock()
	f.errs["subagent_call.get"] = &api.Error{Reason: api.ReasonNotFound, Message: "no call"}
	f.mu.Unlock()

	_, err := attach(t, f).GetSubagentCall(t.Context(), "c")

	require.ErrorIs(t, err, sql.ErrNoRows)
}
