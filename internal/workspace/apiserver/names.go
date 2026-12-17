package apiserver

import (
	"strconv"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
)

func formatInt(n int64) string { return strconv.FormatInt(n, 10) }

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

var mcpKinds = map[mcp.EventType]string{
	mcp.EventStateChanged:         "state_changed",
	mcp.EventToolsListChanged:     "tools_changed",
	mcp.EventPromptsListChanged:   "prompts_changed",
	mcp.EventResourcesListChanged: "resources_changed",
	mcp.EventNeedsAuth:            "needs_auth",
}

func mcpKind(t mcp.EventType) string {
	if name, ok := mcpKinds[t]; ok {
		return name
	}
	return "unknown"
}

// mcpChanged is an MCP server's state as mcp.changed carries it.
func mcpChanged(kind mcp.EventType, name string, state mcp.State, err error, counts mcp.Counts) api.MCPChanged {
	return api.MCPChanged{
		Kind: mcpKind(kind), Name: name, State: state.String(), Error: errString(err),
		Tools: counts.Tools, Prompts: counts.Prompts, Resources: counts.Resources,
	}
}
