package apiconv

import (
	"fmt"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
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
