package agent_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	toolsmcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

// newParent creates a top-level session to run turns in.
func newParent(t *testing.T, f *branchfixture.Fixture) string {
	t.Helper()
	s, err := f.Workspace.CreateSession(f.Context, "parent")
	require.NoError(t, err)
	// A custom title stops the background title request, which would
	// otherwise reach the scripted provider at an unpredictable time.
	require.NoError(t, f.Sessions.Rename(f.Context, s.ID, "parent", true))
	return s.ID
}

// countingServer serves an MCP server with instructions and one tool,
// ping, that takes a required word and counts its calls.
func countingServer(t *testing.T, calls *atomic.Int32) string {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "counting"}, &sdkmcp.ServerOptions{Instructions: "Say hello before calling ping."})
	server.AddTool(&sdkmcp.Tool{Name: "ping", Description: "Replies pong.", InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"word": map[string]any{"type": "string"}}, "required": []string{"word"},
	}}, func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		calls.Add(1)
		return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "pong"}}}, nil
	})
	ts := httptest.NewServer(sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil))
	t.Cleanup(ts.Close)
	return ts.URL
}

func newRoutedFixture(t *testing.T, mcps config.MCPs) *branchfixture.Fixture {
	t.Helper()
	renamed := toolsmcp.OAuthRenameEnabled()
	toolsmcp.SetOAuthRename(false)
	t.Cleanup(func() { toolsmcp.SetOAuthRename(renamed) })
	return branchfixture.New(t, branchfixture.WithAgents("reviewer"), branchfixture.WithMCP(mcps))
}

// toolNames returns the tool names a recorded provider request listed.
func toolNames(t *testing.T, body string) []string {
	t.Helper()
	var req struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	names := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func toolsJSON(t *testing.T, body string) string {
	t.Helper()
	var req struct {
		Tools json.RawMessage `json:"tools"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	return string(req.Tools)
}

func TestCatalogueServerIsReachedOnlyThroughTheCatalogue(t *testing.T) {
	const name = "catroute"
	var calls atomic.Int32
	f := newRoutedFixture(t, config.MCPs{name: {Type: config.MCPHttp, URL: countingServer(t, &calls), Route: config.MCPRouteCatalogue}})
	session := newParent(t, f)
	f.Permissions.AutoApproveSession(session)
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "search_mcp_tools", ToolInput: `{"server":"catroute","query":"ping"}`},
		branchfixture.Response{ToolName: "call_mcp_tool", ToolInput: `{"server":"catroute","tool":"ping","arguments":{"word":"hi"}}`},
		branchfixture.Response{Text: "done"},
	)

	_, err := f.Coordinator.Run(f.Context, session, "ping it")
	require.NoError(t, err)

	requests := f.Provider.Requests()
	require.Len(t, requests, 3)
	first := toolsJSON(t, requests[0].Body)
	for _, req := range requests {
		require.Equal(t, first, toolsJSON(t, req.Body), "the tool list never changes")
		require.NotContains(t, toolNames(t, req.Body), "mcp_catroute_ping")
		require.NotContains(t, req.Body, "Say hello before calling ping.</", "instructions stay out of the system prompt")
	}
	require.Subset(t, toolNames(t, requests[0].Body), []string{"search_mcp_tools", "describe_mcp_tool", "call_mcp_tool"})
	require.Contains(t, requests[1].Body, "Say hello before calling ping.", "search returns the instructions")
	require.Contains(t, requests[2].Body, "pong")
	require.Equal(t, int32(1), calls.Load())
}

func TestAutoListsASmallConnectedServerDirectly(t *testing.T) {
	const name = "catsmall"
	var calls atomic.Int32
	f := newRoutedFixture(t, config.MCPs{name: {Type: config.MCPHttp, URL: countingServer(t, &calls)}})
	session := newParent(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "done"})

	_, err := f.Coordinator.Run(f.Context, session, "hi")
	require.NoError(t, err)

	names := toolNames(t, f.Provider.Requests()[0].Body)
	require.Contains(t, names, "mcp_catsmall_ping")
	require.NotContains(t, names, "search_mcp_tools")
	require.Contains(t, f.Provider.Requests()[0].Body, "Say hello before calling ping.")
}

func TestProxiedCallIsDeniedByARuleOnTheInnerName(t *testing.T) {
	const name = "catdeny"
	var calls atomic.Int32
	f := newRoutedFixture(t, config.MCPs{name: {Type: config.MCPHttp, URL: countingServer(t, &calls), Route: config.MCPRouteCatalogue}})
	session := newParent(t, f)
	require.NoError(t, f.Permissions.GrantSession(session, "mcp_catdeny_*", "", config.PermissionDeny))
	f.Provider.Enqueue(branchfixture.Response{ToolName: "call_mcp_tool", ToolInput: `{"server":"catdeny","tool":"ping","arguments":"{\"word\":\"hi\"}"}`})

	_, err := f.Coordinator.Run(f.Context, session, "ping it")
	require.NoError(t, err)

	require.Zero(t, calls.Load())
	require.Contains(t, toolResultTexts(t, f, session), "Permission denied")
}

func TestAutoApprovedRuleDenialLetsTheRunGoOn(t *testing.T) {
	const name = "catunattended"
	var calls atomic.Int32
	f := newRoutedFixture(t, config.MCPs{name: {Type: config.MCPHttp, URL: countingServer(t, &calls), Route: config.MCPRouteCatalogue}})
	session := newParent(t, f)
	f.Permissions.AutoApproveSession(session)
	require.NoError(t, f.Permissions.GrantSession(session, "mcp_catunattended_*", "", config.PermissionDeny))
	f.Provider.Enqueue(branchfixture.Response{ToolName: "call_mcp_tool", ToolInput: `{"server":"catunattended","tool":"ping","arguments":"{\"word\":\"hi\"}"}`})
	f.Provider.Enqueue(branchfixture.Response{Text: "ping was blocked"})

	_, err := f.Coordinator.Run(f.Context, session, "ping it, then report")
	require.NoError(t, err)

	require.Zero(t, calls.Load())
	requests := f.Provider.Requests()
	require.Len(t, requests, 2, "the run asks the model again after the denial")
	require.Contains(t, requests[1].Body, "Don't try another way to do this")
}

func toolResultTexts(t *testing.T, f *branchfixture.Fixture, session string) string {
	t.Helper()
	msgs, err := f.Messages.List(f.Context, session)
	require.NoError(t, err)
	var out strings.Builder
	for _, msg := range msgs {
		for _, result := range msg.ToolResults() {
			out.WriteString(result.Content + "\n")
		}
	}
	return out.String()
}

func TestSubagentConnectsADeferredCatalogueServerOnItsFirstSearch(t *testing.T) {
	const name = "catsublazy"
	var calls atomic.Int32
	f := newRoutedFixture(t, config.MCPs{name: {Type: config.MCPHttp, URL: countingServer(t, &calls), LazyDescription: "Pings things."}})
	session := newParent(t, f)
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "task", ToolInput: `{"subagent_type":"reviewer","prompt":"find ping","description":"find ping"}`},
		branchfixture.Response{ToolName: "search_mcp_tools", ToolInput: `{"server":"catsublazy","query":"ping"}`},
		branchfixture.Response{Text: "found it"},
		branchfixture.Response{Text: "done"},
	)

	_, err := f.Coordinator.Run(f.Context, session, "delegate")
	require.NoError(t, err)

	requests := f.Provider.Requests()
	require.Len(t, requests, 4)
	sub := toolNames(t, requests[1].Body)
	require.Contains(t, sub, "search_mcp_tools")
	require.Contains(t, requests[2].Body, "- ping: Replies pong.")
	info, _ := toolsmcp.GetState(name)
	require.Equal(t, toolsmcp.StateConnected, info.State, "a lazy server connects like any other")
	require.False(t, info.ConnectedAt.IsZero())
}

func TestADirectCallToACatalogueToolGoesThroughCallMCPTool(t *testing.T) {
	const name = "catdirect"
	var calls atomic.Int32
	f := newRoutedFixture(t, config.MCPs{name: {Type: config.MCPHttp, URL: countingServer(t, &calls), Route: config.MCPRouteCatalogue}})
	session := newParent(t, f)
	f.Permissions.AutoApproveSession(session)
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "mcp_catdirect_ping", ToolInput: `{"word":"hi"}`},
		branchfixture.Response{Text: "done"},
	)

	_, err := f.Coordinator.Run(f.Context, session, "ping it")
	require.NoError(t, err)

	require.Equal(t, int32(1), calls.Load())
	msgs, err := f.Messages.List(f.Context, session)
	require.NoError(t, err)
	var called []string
	for _, msg := range msgs {
		for _, call := range msg.ToolCalls() {
			called = append(called, call.Name+" "+call.Input)
		}
	}
	require.Equal(t, []string{`call_mcp_tool {"server":"catdirect","tool":"ping","arguments":{"word":"hi"}}`}, called)
	require.Contains(t, toolResultTexts(t, f, session), "pong")
}

func TestHooksSeeAProxiedCallOnceUnderTheInnerName(t *testing.T) {
	const name = "cathook"
	var calls atomic.Int32
	f := newRoutedFixture(t, config.MCPs{name: {Type: config.MCPHttp, URL: countingServer(t, &calls), Route: config.MCPRouteCatalogue}})
	dir := t.TempDir()
	inner, anyTool := filepath.Join(dir, "inner.log"), filepath.Join(dir, "any.log")
	f.Config.Config().Hooks = map[string][]config.HookConfig{
		hooks.EventPreToolUse: {
			{Matcher: "^mcp_cathook_.*", Command: `echo "$ANVIL_TOOL_NAME" >> ` + inner},
			{Matcher: ".*", Command: `echo "$ANVIL_TOOL_NAME" >> ` + anyTool},
		},
	}
	require.NoError(t, f.Config.Config().ValidateHooks())
	session := newParent(t, f)
	f.Permissions.AutoApproveSession(session)
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "search_mcp_tools", ToolInput: `{"server":"cathook","query":"ping"}`},
		branchfixture.Response{ToolName: "call_mcp_tool", ToolInput: `{"server":"cathook","tool":"ping","arguments":{"word":"hi"}}`},
		branchfixture.Response{Text: "done"},
	)

	_, err := f.Coordinator.Run(f.Context, session, "ping it")
	require.NoError(t, err)

	got, err := os.ReadFile(inner)
	require.NoError(t, err)
	require.Equal(t, "mcp_cathook_ping\n", string(got), "fires once, under the inner name")
	got, err = os.ReadFile(anyTool)
	require.NoError(t, err)
	require.Equal(t, "search_mcp_tools\nmcp_cathook_ping\n", string(got), "search is hooked like any tool; the proxied call fires once")
	require.Equal(t, int32(1), calls.Load())
}

// Do NOT add t.Parallel(): it arms the mcp package's global initialisation.
func TestTheFirstPromptUsesTheRouteMapNotThePreSnapshotBuild(t *testing.T) {
	const name = "catarmed"
	var calls atomic.Int32
	url := countingServer(t, &calls)
	toolsmcp.ResetInitForTest()
	t.Cleanup(toolsmcp.ResetInitForTest)
	toolsmcp.ArmInit()
	f := newRoutedFixture(t, nil)
	f.Config.Config().MCP = config.MCPs{name: {Type: config.MCPHttp, URL: url, Route: config.MCPRouteCatalogue}}
	t.Cleanup(func() {
		_ = toolsmcp.DisableSingle(f.Config, name)
		toolsmcp.DeleteStateForTest(name)
		toolsmcp.DeleteToolsForTest(name)
	})
	session := newParent(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "done"})

	// The coordinator's eager build happened before the snapshot; the run
	// waits for initialisation and rebuilds from the route map.
	// Initialize keeps its context as the parent of later deferred
	// connections, so it must outlive this test. Cleanup waits for it to
	// return before ResetInitForTest replaces the once it ran under.
	initialised := make(chan struct{})
	t.Cleanup(func() { <-initialised })
	go func() {
		defer close(initialised)
		toolsmcp.Initialize(context.Background(), nil, f.Config, nil)
	}()
	_, err := f.Coordinator.Run(f.Context, session, "hi")
	require.NoError(t, err)

	names := toolNames(t, f.Provider.Requests()[0].Body)
	require.Contains(t, names, "search_mcp_tools")
	require.NotContains(t, names, "mcp_catarmed_ping")
}

func TestAnEnableMCPCallFromAnOldSessionFailsAndTheTurnCarriesOn(t *testing.T) {
	tests := map[string]struct {
		cfg config.MCPConfig
	}{
		"with a catalogue server":  {cfg: config.MCPConfig{Type: config.MCPHttp, LazyDescription: "Pings things."}},
		"with only direct servers": {cfg: config.MCPConfig{Type: config.MCPHttp}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			const server = "catoldenable"
			var calls atomic.Int32
			mcpCfg := tc.cfg
			mcpCfg.URL = countingServer(t, &calls)
			f := newRoutedFixture(t, config.MCPs{server: mcpCfg})
			session := seedOldEnableMCPSession(t, f, server)
			f.Provider.Enqueue(
				branchfixture.Response{ToolName: "enable_mcp", ToolInput: `{"server_name":"catoldenable"}`},
				branchfixture.Response{Text: "done"},
			)

			_, err := f.Coordinator.Run(f.Context, session, "enable it like last time")
			require.NoError(t, err)

			msgs, err := f.Messages.List(f.Context, session)
			require.NoError(t, err)
			var results []message.ToolResult
			for _, msg := range msgs {
				results = append(results, msg.ToolResults()...)
			}
			require.Len(t, results, 2)
			require.False(t, results[0].IsError, "the stored result is untouched")
			require.True(t, results[1].IsError, "the new call ends as an error result")
			require.Contains(t, results[1].Content, "tool not found: enable_mcp")
			requests := f.Provider.Requests()
			require.Len(t, requests, 2, "the turn continues after the error")
			require.Contains(t, requests[0].Body, "Enabled catoldenable MCP", "the stored call is replayed")
			require.NotContains(t, toolNames(t, requests[1].Body), "enable_mcp")
			require.Zero(t, calls.Load())
		})
	}
}

// seedOldEnableMCPSession builds a session as the enable_mcp flow left
// it: a successful enable_mcp call and a palette toggle.
func seedOldEnableMCPSession(t *testing.T, f *branchfixture.Fixture, server string) string {
	t.Helper()
	session := newParent(t, f)
	create := func(params message.CreateMessageParams) string {
		msg, err := f.Messages.Create(f.Context, session, params)
		require.NoError(t, err)
		return msg.ID
	}
	user := create(message.CreateMessageParams{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "enable it"}}})
	call := create(message.CreateMessageParams{Role: message.Assistant, ParentMessageID: user, Parts: []message.ContentPart{
		message.ToolCall{ID: "old-enable", Name: "enable_mcp", Input: `{"server_name":"` + server + `"}`, Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse},
	}})
	result := create(message.CreateMessageParams{Role: message.Tool, ParentMessageID: call, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "old-enable", Name: "enable_mcp", Content: "Enabled " + server + " MCP (1 tools available)"},
	}})
	reply := create(message.CreateMessageParams{Role: message.Assistant, ParentMessageID: result, Parts: []message.ContentPart{
		message.TextContent{Text: "enabled"},
		message.Finish{Reason: message.FinishReasonEndTurn},
	}})
	// The palette wrote toggles without a role.
	create(message.CreateMessageParams{ParentMessageID: reply, MessageType: message.MessageTypeMCPToggle, Parts: []message.ContentPart{
		message.MCPToggleContent{ServerName: server, Enabled: true},
	}})
	return session
}
