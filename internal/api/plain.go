package api

import "encoding/json"

// MetadataEntry is the body of message.write_metadata: a metadata message
// written under the session's current leaf. Parts use Message's encoding.
type MetadataEntry struct {
	SessionID   string          `json:"session_id"`
	MessageType string          `json:"message_type"`
	Role        string          `json:"role,omitempty"`
	Parts       json.RawMessage `json:"parts"`
}

// StoredSubagentCall is a task call's stored link, as subagent_call.get
// returns it. Times are Unix ms; FinishedAt and NotifiedAt are 0 until
// then.
type StoredSubagentCall struct {
	ID         string  `json:"id"`
	SessionID  string  `json:"session_id"`
	Kind       string  `json:"kind"`
	Cost       float64 `json:"cost"`
	CreatedAt  int64   `json:"created_at"`
	FinishedAt int64   `json:"finished_at,omitempty"`
	Background bool    `json:"background,omitempty"`
	State      string  `json:"state,omitempty"`
	// InstanceID, PID and InstanceStartToken name the process running a
	// background call.
	InstanceID         string `json:"instance_id,omitempty"`
	PID                int    `json:"pid,omitempty"`
	InstanceStartToken int64  `json:"instance_start_token,omitempty"`
	Result             string `json:"result,omitempty"`
	NotifiedAt         int64  `json:"notified_at,omitempty"`
}

// EventMCPAuthProgress is the type of an MCPAuthProgress state event,
// keyed mcp_auth:<name> in the project scope.
const EventMCPAuthProgress = "mcp_auth.progress"

// MCPAuthProgress is how far the server's OAuth flow for an MCP server has
// got. Stage is discovering, registering, awaiting_browser, exchanging or
// persisting. It carries no URL: agents may read the stream, and the
// server opens the browser itself.
type MCPAuthProgress struct {
	Name  string `json:"name"`
	Stage string `json:"stage"`
}

// MCPRoutes is how each MCP server's tools reach the model, in name order.
// Enabled is false until MCP initialisation has finished.
type MCPRoutes struct {
	Routes  []MCPRoute `json:"routes"`
	Enabled bool       `json:"enabled"`
}

// MCPRoute is one server's route: through the catalogue or listed
// directly, and why.
type MCPRoute struct {
	Server    string `json:"server"`
	Catalogue bool   `json:"catalogue"`
	Reason    string `json:"reason"`
	Short     string `json:"short"`
}

// MCPResource is a resource an MCP server offers, for mcp.resource_list,
// which lists them in server order.
type MCPResource struct {
	Server   string `json:"server"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	MIMEType string `json:"mime_type,omitempty"`
}

// MCPResourceContents is one part of an MCP resource. Blob is base64 in
// JSON.
type MCPResourceContents struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mime_type,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     []byte `json:"blob,omitempty"`
}

// PermissionAnswerResult is permission.answer's result. RuleError is set
// when allow_session or allow_forever couldn't save a rule; the prompt was
// still allowed once.
type PermissionAnswerResult struct {
	RuleError string `json:"rule_error,omitempty"`
}
