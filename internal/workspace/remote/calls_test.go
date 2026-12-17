package remote_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

func TestCallsReturnTheServersResult(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent.steer_take_back", map[string]any{"text": "taken"})
	f.result("session.carry_results", map[string]any{"leaf_id": "leaf"})
	f.result("branch_summary.start", map[string]any{"run_id": "run"})
	f.result("branch_summary.agents", []string{"summarizer"})
	f.result("branch_summary.worth", map[string]any{"worth": true})
	f.result("permission.unresolved_count", map[string]any{"count": 4})
	f.result("filetracker.last_read", map[string]any{"read_at": 1500})
	f.result("filetracker.list", []string{"/a"})
	f.result("project.init_prompt", map[string]any{"prompt": "init"})
	f.result("mcp.routes", api.MCPRoutes{Routes: []api.MCPRoute{{Server: "gh"}}, Enabled: true})
	f.result("mcp.resource_read", []api.MCPResourceContents{{URI: "u", Text: "body"}})
	f.result("mcp.resource_list", []api.MCPResource{{Server: "gh", URI: "u", Name: "notes", MIMEType: "text/plain"}})
	f.result("mcp.prompt_get", map[string]any{"text": "prompt"})
	w := attach(t, f)
	ctx := t.Context()

	text, err := w.AgentTakeBackSubagentSteer("child", "1")
	require.NoError(t, err)
	require.Equal(t, "taken", text)

	leaf, err := w.AgentCarryResults(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, "leaf", leaf)

	run, err := w.AgentStartBranchSummary(agent.BranchSummaryRequest{SessionID: "s"})
	require.NoError(t, err)
	require.Equal(t, "run", run)

	require.Equal(t, []string{"summarizer"}, w.AgentBranchSummarizers())

	worth, err := w.AgentBranchWorthSummarizing(ctx, "a", "b")
	require.NoError(t, err)
	require.True(t, worth)

	count, err := w.PermissionUnresolvedCount(ctx, time.Time{})
	require.NoError(t, err)
	require.Equal(t, 4, count)

	require.True(t, time.UnixMilli(1500).Equal(w.FileTrackerLastReadTime(ctx, "s", "/a")))

	paths, err := w.FileTrackerListReadFiles(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, []string{"/a"}, paths)

	prompt, err := w.InitializePrompt()
	require.NoError(t, err)
	require.Equal(t, "init", prompt)

	routes, enabled := w.MCPRoutes()
	require.True(t, enabled)
	require.Equal(t, []agenttools.MCPRouteInfo{{Server: "gh"}}, routes)

	require.Equal(t, []workspace.MCPResource{{Server: "gh", URI: "u", Name: "notes", MIMEType: "text/plain"}}, w.MCPResources())

	contents, err := w.ReadMCPResource(ctx, "gh", "u")
	require.NoError(t, err)
	require.Equal(t, []workspace.MCPResourceContents{{URI: "u", Text: "body"}}, contents)

	got, err := w.GetMCPPrompt("gh", "p", nil)
	require.NoError(t, err)
	require.Equal(t, "prompt", got)
}

func TestCallsReportTheServersFailure(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	for _, method := range []string{
		"subagent.steer_take_back", "session.carry_results", "branch_summary.start", "branch_summary.agents",
		"branch_summary.worth", "permission.unresolved_count", "filetracker.last_read", "filetracker.list",
		"project.init_prompt", "mcp.routes", "mcp.resource_read", "mcp.prompt_get",
		"mcp.resource_list",
	} {
		f.result(method, map[string]any{})
		f.fail(method, "down")
	}
	w := attach(t, f)
	ctx := t.Context()

	_, err := w.AgentTakeBackSubagentSteer("child", "1")
	require.ErrorContains(t, err, "down")
	_, err = w.AgentCarryResults(ctx, "s")
	require.ErrorContains(t, err, "down")
	_, err = w.AgentStartBranchSummary(agent.BranchSummaryRequest{SessionID: "s"})
	require.ErrorContains(t, err, "down")
	require.Nil(t, w.AgentBranchSummarizers())
	_, err = w.AgentBranchWorthSummarizing(ctx, "a", "b")
	require.ErrorContains(t, err, "down")
	_, err = w.PermissionUnresolvedCount(ctx, time.Time{})
	require.ErrorContains(t, err, "down")
	require.True(t, w.FileTrackerLastReadTime(ctx, "s", "/a").IsZero())
	_, err = w.FileTrackerListReadFiles(ctx, "s")
	require.ErrorContains(t, err, "down")
	_, err = w.InitializePrompt()
	require.ErrorContains(t, err, "down")
	routes, enabled := w.MCPRoutes()
	require.Nil(t, routes)
	require.False(t, enabled)
	require.Empty(t, w.MCPResources())
	_, err = w.ReadMCPResource(ctx, "gh", "u")
	require.ErrorContains(t, err, "down")
	_, err = w.GetMCPPrompt("gh", "p", nil)
	require.ErrorContains(t, err, "down")
}

// TestFireAndForgetCallsLogOnlyTheirFailures covers the calls whose
// signatures leave no room for an error, so a failure shows only in the log.
func TestFireAndForgetCallsLogOnlyTheirFailures(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		method  string
		key     string
		warning string
		run     func(ctx context.Context, w *remote.Workspace, value string)
	}{
		"cancel branch summary": {
			method: "branch_summary.cancel", key: "session", warning: "Failed to cancel an attached branch summary",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.AgentCancelBranchSummary(v) },
		},
		"default small model": {
			method: "model.default_small", key: "provider", warning: "Failed to read the attached default small model",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.GetDefaultSmallModel(v) },
		},
		"record a file read": {
			method: "filetracker.record_read", key: "path", warning: "Failed to record an attached file read",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.FileTrackerRecordRead(ctx, "s", v) },
		},
		"start an LSP": {
			method: "lsp.start", key: "path", warning: "Failed to start the attached LSP",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.LSPStart(ctx, v) },
		},
		"refresh MCP tools": {
			method: "mcp.refresh", key: "name", warning: "Failed to refresh an attached MCP server",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.RefreshMCPTools(ctx, v) },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			ok := unique(t)
			failed := unique(t)

			tc.run(t.Context(), w, ok)
			f.fail(tc.method, "down")
			tc.run(t.Context(), w, failed)

			require.Empty(t, warnings(tc.key, ok))
			require.Equal(t, []string{tc.warning}, warnings(tc.key, failed))
		})
	}
}
