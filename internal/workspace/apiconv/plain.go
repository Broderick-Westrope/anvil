package apiconv

import (
	"fmt"
	"time"

	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// MetadataEntry converts a metadata message for sessionID to its wire form.
func MetadataEntry(sessionID string, p message.CreateMessageParams) (api.MetadataEntry, error) {
	parts, err := message.EncodeParts(p.Parts)
	if err != nil {
		return api.MetadataEntry{}, fmt.Errorf("encode metadata parts: %w", err)
	}
	return api.MetadataEntry{SessionID: sessionID, MessageType: string(p.MessageType), Role: string(p.Role), Parts: parts}, nil
}

// FromMetadataEntry converts a wire metadata message back. The parent is
// left empty: the session's leaf decides it.
func FromMetadataEntry(e api.MetadataEntry) (message.CreateMessageParams, error) {
	parts, err := message.DecodeParts(e.Parts)
	if err != nil {
		return message.CreateMessageParams{}, fmt.Errorf("decode metadata parts: %w", err)
	}
	return message.CreateMessageParams{Role: message.MessageRole(e.Role), MessageType: message.MessageType(e.MessageType), Parts: parts}, nil
}

// StoredSubagentCall converts a task call's link to its wire form.
func StoredSubagentCall(c session.SubagentCall) api.StoredSubagentCall {
	return api.StoredSubagentCall{
		ID: c.ID, SessionID: c.SessionID, Kind: string(c.Kind), Cost: c.Cost,
		CreatedAt: c.CreatedAt * 1000, FinishedAt: c.FinishedAt * 1000,
		Background: c.Background, State: string(c.State), InstanceID: c.InstanceID, PID: c.Pid,
		InstanceStartToken: c.InstanceStartToken, Result: c.Result, NotifiedAt: c.NotifiedAt * 1000,
	}
}

// FromStoredSubagentCall converts a wire task call link back.
func FromStoredSubagentCall(c api.StoredSubagentCall) session.SubagentCall {
	return session.SubagentCall{
		ID: c.ID, SessionID: c.SessionID, Kind: session.SubagentCallKind(c.Kind), Cost: c.Cost,
		CreatedAt: c.CreatedAt / 1000, FinishedAt: c.FinishedAt / 1000,
		Background: c.Background, State: session.SubagentCallState(c.State), InstanceID: c.InstanceID, Pid: c.PID,
		InstanceStartToken: c.InstanceStartToken, Result: c.Result, NotifiedAt: c.NotifiedAt / 1000,
	}
}

// UnixMillis converts t to the wire's Unix ms, with 0 for the zero time.
func UnixMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// FromUnixMillis converts wire Unix ms back, with 0 as the zero time.
func FromUnixMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

var mcpAuthStages = map[mcpauth.Stage]string{
	mcpauth.StageDiscovering:     "discovering",
	mcpauth.StageRegistering:     "registering",
	mcpauth.StageAwaitingBrowser: "awaiting_browser",
	mcpauth.StageExchanging:      "exchanging",
	mcpauth.StagePersisting:      "persisting",
}

// MCPAuthStage names an OAuth flow stage on the wire.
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

// MCPRoutes converts the MCP route table to its wire form.
func MCPRoutes(routes []agenttools.MCPRouteInfo, enabled bool) api.MCPRoutes {
	out := api.MCPRoutes{Routes: make([]api.MCPRoute, 0, len(routes)), Enabled: enabled}
	for _, r := range routes {
		out.Routes = append(out.Routes, api.MCPRoute{Server: r.Server, Catalogue: r.Catalogue, Reason: r.Reason, Short: r.Short})
	}
	return out
}

// FromMCPRoutes converts a wire route table back.
func FromMCPRoutes(r api.MCPRoutes) ([]agenttools.MCPRouteInfo, bool) {
	var out []agenttools.MCPRouteInfo
	for _, route := range r.Routes {
		out = append(out, agenttools.MCPRouteInfo{Server: route.Server, Catalogue: route.Catalogue, Reason: route.Reason, Short: route.Short})
	}
	return out, r.Enabled
}
