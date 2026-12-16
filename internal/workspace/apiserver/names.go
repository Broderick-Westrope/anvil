package apiserver

import (
	"strconv"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/skills"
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

var lspStates = map[lsp.ServerState]string{
	lsp.StateUnstarted: "unstarted",
	lsp.StateStarting:  "starting",
	lsp.StateReady:     "ready",
	lsp.StateError:     "error",
	lsp.StateStopped:   "stopped",
	lsp.StateDisabled:  "disabled",
}

func lspStateName(s lsp.ServerState) string {
	if name, ok := lspStates[s]; ok {
		return name
	}
	return "unknown"
}

func skillStateName(s skills.DiscoveryState) string {
	if s == skills.StateError {
		return "error"
	}
	return "normal"
}
