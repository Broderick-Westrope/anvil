package apiconv

import (
	"fmt"

	"github.com/Broderick-Westrope/anvil/internal/api"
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
