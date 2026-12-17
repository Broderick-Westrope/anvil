package apiserver_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/stretchr/testify/require"
)

func TestPermissionUnresolvedCountCountsLoggedDecisions(t *testing.T) {
	h := start(t, false)
	for _, id := range []string{"d1", "d2"} {
		require.NoError(t, h.f.Queries.InsertPermissionDecision(t.Context(), db.InsertPermissionDecisionParams{
			ID: id, ToolName: "bash", Input: "git status", InputSegments: "[]", WorkingDir: "/project", SessionID: "s", DecidedBy: "human", Verdict: "allow",
		}))
	}

	var got struct {
		Count int `json:"count"`
	}
	_, err := h.client("tui").Call(t.Context(), "permission.unresolved_count", map[string]any{"since": 0}, &got)
	require.NoError(t, err)

	require.Equal(t, 2, got.Count)
}

func TestDisablingDockerMCPReturnsTheNewConfig(t *testing.T) {
	h := start(t, false)

	var res api.ConfigWriteResult
	_, err := h.client("tui").Call(t.Context(), "mcp.docker_set", map[string]any{"enabled": false}, &res)
	require.NoError(t, err)

	require.NotEmpty(t, res.Config.Models, "the result carries the config after the write")
}
