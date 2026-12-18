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
