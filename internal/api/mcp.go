package api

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
