package agent

import (
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
)

// toolAccess decides which tools an agent may use. Built-in tools follow
// the agent's AllowedTools filter and the global DisabledTools list; MCP
// tools and the MCP catalogue follow the agent's AllowedMCP map.
type toolAccess struct {
	allowedTools  []string
	disabledTools []string
	allowedMCP    map[string][]string
	// deniedTools and deniedMCPServers are withheld from the agent's role
	// whatever its config says.
	deniedTools      []string
	deniedMCPServers []string
}

// newToolAccess returns the access rules for agent. An invalid
// AllowedTools filter allows every built-in tool, and the error says why.
func newToolAccess(agent config.Agent, opts *config.Options) (toolAccess, error) {
	access := toolAccess{allowedTools: agent.AllowedTools, allowedMCP: agent.AllowedMCP}
	if opts != nil {
		access.disabledTools = opts.DisabledTools
	}
	err := config.ValidateFilterList(agent.AllowedTools)
	if err != nil {
		access.allowedTools = nil
	}
	return access, err
}

// allowsTool reports whether the agent may use the built-in tool name. The
// job tools come with bash, because bash can move any command to the
// background, unless the filter excludes them by name ("!job_kill").
func (a toolAccess) allowsTool(name string) bool {
	if slices.Contains(a.disabledTools, name) || slices.Contains(a.deniedTools, name) {
		return false
	}
	if config.FilterAllows(a.allowedTools, name) {
		return true
	}
	return slices.Contains(tools.JobToolNames(), name) &&
		config.FilterAllows(a.allowedTools, tools.BashToolName) &&
		!slices.Contains(a.allowedTools, "!"+name)
}

// allowsCatalogueTool reports whether the agent may have the catalogue
// tool name. The catalogue stands in for MCP tools, which AllowedTools
// doesn't restrict, so a positive list naming only built-ins keeps it.
// DisabledTools removes it, and so does a "!name" entry in a negative
// list.
func (a toolAccess) allowsCatalogueTool(name string) bool {
	return !slices.Contains(a.disabledTools, name) && !slices.Contains(a.allowedTools, "!"+name)
}

// allowsMCPTool reports whether the agent may use the tool named tool from
// the MCP server. A nil AllowedMCP allows everything; otherwise the server
// must be listed, with either no tools (all of them) or this tool.
func (a toolAccess) allowsMCPTool(server, tool string) bool {
	if slices.Contains(a.deniedMCPServers, server) {
		return false
	}
	if a.allowedMCP == nil {
		return true
	}
	serverTools, ok := a.allowedMCP[server]
	return ok && (len(serverTools) == 0 || slices.Contains(serverTools, tool))
}

// allowsMCPServer reports whether the agent may use the MCP server at
// all: AllowedMCP is nil or lists the server.
func (a toolAccess) allowsMCPServer(server string) bool {
	if slices.Contains(a.deniedMCPServers, server) {
		return false
	}
	if a.allowedMCP == nil {
		return true
	}
	_, ok := a.allowedMCP[server]
	return ok
}

// reachableMCPs returns the enabled servers in mcps the agent can use, each
// mapped to its allowed tools (nil for all), for the orchestrator to route
// by, or nil when no server is enabled. A server is left out when it is
// outside AllowedMCP, or reached only through the catalogue while
// call_mcp_tool is denied. It reads config, not connection state, so the
// prompt stays stable. Known gaps:
//   - A server routed direct only by "auto" counts as catalogue, so an agent
//     without call_mcp_tool may be under-reported.
//   - A server that failed to connect, or was toggled from the MCP palette,
//     keeps its listing.
//   - Server-wide enabled_tools and disabled_tools are not applied.
//   - The orchestrator's own reach isn't shown; the step-3 advice to do the
//     work itself assumes it is unrestricted, as it is by default.
func (a toolAccess) reachableMCPs(mcps config.MCPs) map[string][]string {
	canCallCatalogue := a.allowsCatalogueTool(tools.CallMCPToolToolName)
	var reachable map[string][]string
	for server, mcp := range mcps {
		if mcp.Disabled {
			continue
		}
		// Allocating on the first enabled server keeps the result nil when
		// none is enabled, so the prompt says nothing rather than "none".
		if reachable == nil {
			reachable = map[string][]string{}
		}
		reachableRoute := canCallCatalogue || listedDirectByConfig(server, mcp)
		if reachableRoute && a.allowsMCPServer(server) {
			reachable[server] = a.allowedMCP[server]
		}
	}
	return reachable
}
