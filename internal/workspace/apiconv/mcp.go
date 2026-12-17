package apiconv

import (
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
)

var mcpAuthStages = map[mcpauth.Stage]string{
	mcpauth.StageDiscovering:     "discovering",
	mcpauth.StageRegistering:     "registering",
	mcpauth.StageAwaitingBrowser: "awaiting_browser",
	mcpauth.StageExchanging:      "exchanging",
	mcpauth.StagePersisting:      "persisting",
}

func MCPAuthStage(s mcpauth.Stage) string { return mcpAuthStages[s] }

// FromMCPAuthStage converts a wire stage name back; false for a name this
// binary doesn't know.
func FromMCPAuthStage(name string) (mcpauth.Stage, bool) {
	for stage, n := range mcpAuthStages {
		if n == name {
			return stage, true
		}
	}
	return 0, false
}

func MCPRoutes(routes []agenttools.MCPRouteInfo, enabled bool) api.MCPRoutes {
	out := api.MCPRoutes{Routes: make([]api.MCPRoute, 0, len(routes)), Enabled: enabled}
	for _, r := range routes {
		out.Routes = append(out.Routes, api.MCPRoute{Server: r.Server, Catalogue: r.Catalogue, Reason: r.Reason, Short: r.Short})
	}
	return out
}

func FromMCPRoutes(r api.MCPRoutes) ([]agenttools.MCPRouteInfo, bool) {
	var out []agenttools.MCPRouteInfo
	for _, route := range r.Routes {
		out = append(out, agenttools.MCPRouteInfo{Server: route.Server, Catalogue: route.Catalogue, Reason: route.Reason, Short: route.Short})
	}
	return out, r.Enabled
}
