package agent

import (
	"testing"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	toolsmcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

var catalogueToolNames = []string{tools.CallMCPToolToolName, tools.DescribeMCPToolToolName, tools.SearchMCPToolsToolName}

func TestCatalogueToolsFollowAllowedMCPNotTheBuiltInFilter(t *testing.T) {
	const server = "test-cat-access"
	renamed := toolsmcp.OAuthRenameEnabled()
	toolsmcp.SetOAuthRename(false)
	t.Cleanup(func() { toolsmcp.SetOAuthRename(renamed) })
	cfg := connectMCPServers(t, map[string]string{server: ""})
	m := cfg.Config().MCP[server]
	m.Route = config.MCPRouteCatalogue
	cfg.Config().MCP[server] = m
	c := &coordinator{cfg: cfg}

	tests := map[string]struct {
		agent    config.Agent
		disabled []string
		want     []string
	}{
		"built-ins only, server allowed": {
			agent: config.Agent{ID: "explorer", AllowedTools: []string{"glob", "grep", "ls", "view"}, AllowedMCP: map[string][]string{server: {}}},
			want:  []string{tools.CallMCPToolToolName, tools.DescribeMCPToolToolName, "glob", "grep", "ls", tools.SearchMCPToolsToolName, "view"},
		},
		"server not allowed": {
			agent: config.Agent{ID: "explorer", AllowedTools: []string{"view"}, AllowedMCP: map[string][]string{}},
			want:  []string{"view"},
		},
		"negative list removes them": {
			agent: config.Agent{ID: "fixer", AllowedTools: []string{"!call_mcp_tool", "!search_mcp_tools", "!describe_mcp_tool", "!bash"}, AllowedMCP: map[string][]string{server: {}}},
		},
		"globally disabled": {
			agent:    config.Agent{ID: "explorer", AllowedTools: []string{"view"}},
			disabled: []string{tools.CallMCPToolToolName},
			want:     []string{tools.DescribeMCPToolToolName, tools.SearchMCPToolsToolName, "view"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			cfg.Config().Options.DisabledTools = tc.disabled
			built, _, err := c.buildToolsWithState(t.Context(), tc.agent, 1, nil, nil, nil, nil, nil)
			require.NoError(t, err)
			var names []string
			for _, tool := range built {
				names = append(names, tool.Info().Name)
			}
			require.NotContains(t, names, "mcp_"+server+"_ping")
			if tc.want == nil {
				for _, catalogue := range catalogueToolNames {
					require.NotContains(t, names, catalogue)
				}
				require.Contains(t, names, "view", "every other built-in stays")
				return
			}
			require.Equal(t, tc.want, names)
		})
	}
}

func TestAllDirectRoutesBuildTheSameToolListAsUnroutedServers(t *testing.T) {
	const first, second = "test-alldirect-a", "test-alldirect-b"
	renamed := toolsmcp.OAuthRenameEnabled()
	toolsmcp.SetOAuthRename(false)
	t.Cleanup(func() { toolsmcp.SetOAuthRename(renamed) })
	cfg := connectMCPServers(t, map[string]string{first: "First says hi.", second: "Second says hi."})
	for _, name := range []string{first, second} {
		m := cfg.Config().MCP[name]
		m.Route = config.MCPRouteDirect
		cfg.Config().MCP[name] = m
	}
	agent := config.Agent{ID: "all"}
	describe := func(c *coordinator) (string, string) {
		built, listing, err := c.buildToolsWithState(t.Context(), agent, 1, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		var out string
		for _, tool := range built {
			info := tool.Info()
			out += info.Name + "|" + info.Description + "\n"
		}
		return out, mcpInstructions(listing)
	}

	routedTools, routedPrompt := describe(&coordinator{cfg: cfg})
	// An empty route map is how servers unknown to the snapshot (and so
	// every server before this change) are handled.
	unroutedTools, unroutedPrompt := describe(&coordinator{cfg: cfg, routes: mcpRoutes{}})

	require.Equal(t, unroutedTools, routedTools)
	require.Equal(t, unroutedPrompt, routedPrompt)
	require.Contains(t, routedPrompt, "First says hi.")
}

func TestACatalogueServerDoesNotHideTheDirectServersAfterIt(t *testing.T) {
	const catalogue, direct = "test-order-a", "test-order-b"
	renamed := toolsmcp.OAuthRenameEnabled()
	toolsmcp.SetOAuthRename(false)
	t.Cleanup(func() { toolsmcp.SetOAuthRename(renamed) })
	cfg := connectMCPServers(t, map[string]string{catalogue: "", direct: ""})
	m := cfg.Config().MCP[catalogue]
	m.Route = config.MCPRouteCatalogue
	cfg.Config().MCP[catalogue] = m
	c := &coordinator{cfg: cfg}

	built, _, err := c.buildToolsWithState(t.Context(), config.Agent{ID: "all"}, 1, nil, nil, nil, nil, nil)

	require.NoError(t, err)
	var names []string
	for _, tool := range built {
		names = append(names, tool.Info().Name)
	}
	require.NotContains(t, names, "mcp_"+catalogue+"_ping")
	require.Contains(t, names, "mcp_"+direct+"_ping")
}

// Not parallel: connectMCPServers registers global MCP state.
func TestALazyServerMissingFromTheRouteMapIsListedOnceConnected(t *testing.T) {
	const lazy = "test-unrouted-lazy"
	renamed := toolsmcp.OAuthRenameEnabled()
	toolsmcp.SetOAuthRename(false)
	t.Cleanup(func() { toolsmcp.SetOAuthRename(renamed) })
	cfg := connectMCPServers(t, map[string]string{lazy: "Unrouted says hi."}, lazy)
	// An empty route map is how a server missing from the startup
	// snapshot, such as one disabled in config at startup, is handled.
	c := &coordinator{cfg: cfg, routes: mcpRoutes{}}
	built, listing, err := c.buildToolsWithState(t.Context(), config.Agent{ID: "all"}, 1, nil, nil, nil, nil, nil)
	require.NoError(t, err)

	env := testEnv(t)
	sess := newTestSession(t, env)
	model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
		return textReply("done", fantasy.FinishReasonStop, fantasy.Usage{InputTokens: 1}), nil
	}}
	a := turnAgent(env, model, "system", 200_000, built...)
	a.SetMCPListing(listing)
	_, err = a.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "go", NonInteractive: true})
	require.NoError(t, err)

	calls := model.recorded()
	require.Len(t, calls, 1)
	var names []string
	for _, tool := range calls[0].Tools {
		names = append(names, tool.GetName())
	}
	require.Contains(t, names, "mcp_"+lazy+"_ping")
	require.NotContains(t, names, "enable_mcp")
	require.Contains(t, textOf(calls[0].Prompt[0]), "Unrouted says hi.")
}

// Not parallel: connectMCPServers registers global MCP state.
func TestTheCatalogueResolvesOnlyTheToolsAllowedMCPNames(t *testing.T) {
	const server = "test-cat-pertool"
	renamed := toolsmcp.OAuthRenameEnabled()
	toolsmcp.SetOAuthRename(false)
	t.Cleanup(func() { toolsmcp.SetOAuthRename(renamed) })
	cfg := connectMCPServers(t, map[string]string{server: ""}, server)
	c := &coordinator{cfg: cfg}
	tests := map[string]struct {
		allowed []string
		want    []string
	}{
		"the tool is named":     {allowed: []string{"ping"}, want: []string{"mcp_" + server + "_ping"}},
		"another tool is named": {allowed: []string{"other"}},
		"the whole server":      {allowed: nil, want: []string{"mcp_" + server + "_ping"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			access, err := newToolAccess(config.Agent{ID: "fixer", AllowedMCP: map[string][]string{server: tc.allowed}}, cfg.Config().Options)
			require.NoError(t, err)
			mcpTools := c.newAgentMCPTools(access, nil)
			require.True(t, mcpTools.routes.isCatalogue(server), "a lazy server goes through the catalogue")

			var names []string
			for _, tool := range mcpTools.resolve(server) {
				names = append(names, tool.MCP.Name())
			}
			require.Equal(t, tc.want, names)
		})
	}
}

func TestTheChiefGetsEveryToolAndInstructionAnOrchestratorGets(t *testing.T) {
	const server = "terminal"
	renamed := toolsmcp.OAuthRenameEnabled()
	toolsmcp.SetOAuthRename(false)
	t.Cleanup(func() { toolsmcp.SetOAuthRename(renamed) })
	cfg := connectMCPServers(t, map[string]string{server: "Drive terminals."})
	m := cfg.Config().MCP[server]
	m.Route = config.MCPRouteDirect
	cfg.Config().MCP[server] = m
	build := func(depth int) ([]string, string) {
		built, listing, err := (&coordinator{cfg: cfg}).buildToolsWithState(t.Context(), config.Agent{ID: config.AgentOrchestrator}, depth, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		var names []string
		for _, tool := range built {
			names = append(names, tool.Info().Name)
		}
		return names, mcpInstructions(listing)
	}

	orchestratorTools, orchestratorPrompt := build(orchestratorDepth)
	asChief(cfg)
	chiefTools, chiefPrompt := build(chiefDepth)

	require.Contains(t, orchestratorTools, "mcp_"+server+"_ping")
	for _, name := range []string{tools.EditToolName, tools.MultiEditToolName, tools.WriteToolName, tools.DownloadToolName, tools.RenameToolName} {
		require.Contains(t, chiefTools, name)
	}
	require.Subset(t, chiefTools, orchestratorTools)
	require.Contains(t, orchestratorPrompt, "Drive terminals.")
	require.Equal(t, orchestratorPrompt, chiefPrompt)
}
