package apiserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	toolsmcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func notesServer(t *testing.T) string {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "notes"}, nil)
	server.AddTool(&sdkmcp.Tool{Name: "ping", Description: "Replies pong.", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "pong"}}}, nil
		})
	server.AddResource(&sdkmcp.Resource{URI: "notes://today", Name: "today", MIMEType: "text/plain"},
		func(context.Context, *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			return &sdkmcp.ReadResourceResult{Contents: []*sdkmcp.ResourceContents{{URI: "notes://today", MIMEType: "text/plain", Text: "ship it"}}}, nil
		})
	server.AddPrompt(&sdkmcp.Prompt{Name: "greet", Arguments: []*sdkmcp.PromptArgument{{Name: "who"}}},
		func(_ context.Context, req *sdkmcp.GetPromptRequest) (*sdkmcp.GetPromptResult, error) {
			return &sdkmcp.GetPromptResult{Messages: []*sdkmcp.PromptMessage{{Role: "user", Content: &sdkmcp.TextContent{Text: "hi " + req.Params.Arguments["who"]}}}}, nil
		})
	ts := httptest.NewServer(sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil))
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestAttachedMCPCalls(t *testing.T) {
	h := serve(t, branchfixture.New(t, branchfixture.WithMCP(config.MCPs{"notes": {Type: config.MCPHttp, URL: notesServer(t)}})))
	w := attachLive(t, h)
	ctx := t.Context()

	routes, ready := w.MCPRoutes()
	wantRoutes, wantReady := h.f.Workspace.MCPRoutes()
	require.Equal(t, wantReady, ready)
	require.Equal(t, wantRoutes, routes)

	contents, err := w.ReadMCPResource(ctx, "notes", "notes://today")
	require.NoError(t, err)
	require.Len(t, contents, 1)
	require.Equal(t, "ship it", contents[0].Text)
	require.Equal(t, "text/plain", contents[0].MIMEType)
	prompt, err := w.GetMCPPrompt("notes", "greet", map[string]string{"who": "Brodie"})
	require.NoError(t, err)
	require.Equal(t, "hi Brodie", prompt)

	w.RefreshMCPTools(ctx, "notes")
	w.MCPRefreshPrompts(ctx, "notes")
	w.MCPRefreshResources(ctx, "notes")

	resources := w.MCPResources()
	require.Equal(t, h.f.Workspace.MCPResources(), resources)
	require.Contains(t, resources, workspace.MCPResource{Server: "notes", URI: "notes://today", Name: "today", MIMEType: "text/plain"})

	require.NoError(t, w.DisableMCP("notes"))
	state, _ := toolsmcp.GetState("notes")
	require.Equal(t, toolsmcp.StateDisabled, state.State)
	require.NoError(t, w.EnableMCP(ctx, "notes"))
	state, _ = toolsmcp.GetState("notes")
	require.Equal(t, toolsmcp.StateConnected, state.State)
}

func TestMCPRefreshRefusesAnUnknownKind(t *testing.T) {
	h := start(t, false)

	_, err := h.client("gui").Call(t.Context(), "mcp.refresh", map[string]any{"name": "x", "what": "everything"}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}

func failingRegistration(t *testing.T) string {
	t.Helper()
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := ts.URL
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": base + "/mcp", "authorization_servers": []string{base}})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
				"registration_endpoint": base + "/register",
			})
		case "/register":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.Header().Set("WWW-Authenticate", `Bearer realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/mcp"
}

func TestAttachedMCPAuthenticateReportsServerProgress(t *testing.T) {
	url := failingRegistration(t)
	h := serve(t, branchfixture.New(t, branchfixture.WithMCP(config.MCPs{"guarded": {Type: config.MCPHttp, URL: url, Auth: config.MCPAuthOAuth}})))
	w := attachLive(t, h)
	var mu sync.Mutex
	var stages []mcpauth.Stage

	err := w.MCPAuthenticate(t.Context(), "guarded", func(string) error {
		t.Error("the server opens the browser, not the client")
		return nil
	}, func(stage mcpauth.Stage, _ string) {
		mu.Lock()
		defer mu.Unlock()
		stages = append(stages, stage)
	})

	require.Error(t, err)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []mcpauth.Stage{mcpauth.StageRegistering}, stages)
}

func TestMCPToggleRebuildsAndPublishesTheConfig(t *testing.T) {
	h := serve(t, branchfixture.New(t, branchfixture.WithMCP(config.MCPs{"notes": {Type: config.MCPHttp, URL: notesServer(t)}})))
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeProject}, "")

	var res api.ConfigWriteResult
	_, err := c.Call(t.Context(), "mcp.set_enabled", map[string]any{"name": "notes", "enabled": false}, &res)
	require.NoError(t, err)

	require.Empty(t, res.RebuildError)
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventMCPChanged })
}

func TestDisablingDockerMCPReturnsTheNewConfig(t *testing.T) {
	h := start(t, false)

	var res api.ConfigWriteResult
	_, err := h.client("tui").Call(t.Context(), "mcp.docker_set", map[string]any{"enabled": false}, &res)
	require.NoError(t, err)

	require.NotEmpty(t, res.Config.Models, "the result carries the config after the write")
}

func TestEnablingAnUnconfiguredMCPFails(t *testing.T) {
	h := start(t, false)

	_, err := h.client("tui").Call(t.Context(), "mcp.set_enabled", map[string]any{"name": "nowhere-mcp", "enabled": true}, nil)

	require.ErrorContains(t, err, "not found in configuration")
}
