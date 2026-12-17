package apiserver_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/stretchr/testify/require"
)

func TestAttachedHostReads(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()

	since := time.Now().Add(-time.Hour)
	count, err := w.PermissionUnresolvedCount(ctx, since)
	require.NoError(t, err)
	wantCount, err := h.f.Workspace.PermissionUnresolvedCount(ctx, since)
	require.NoError(t, err)
	require.Equal(t, wantCount, count)
	prompt, err := w.InitializePrompt()
	require.NoError(t, err)
	wantPrompt, err := h.f.Workspace.InitializePrompt()
	require.NoError(t, err)
	require.Equal(t, wantPrompt, prompt)
	require.NotEmpty(t, prompt)

	w.LSPStart(ctx, filepath.Join(h.f.Workspace.WorkingDir(), "main.go"))
	w.LSPStopAll(ctx)
}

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
