// Package apiconv converts between Anvil's internal types and the wire
// types of package api, in both directions: the server converts what it
// sends and the Go client converts back, so the TUI keeps its own types.
package apiconv

import (
	"fmt"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// Session converts a session to its wire form.
func Session(s session.Session) api.Session {
	todos := make([]api.Todo, 0, len(s.Todos))
	for _, t := range s.Todos {
		todos = append(todos, api.Todo{Content: t.Content, Status: string(t.Status), ActiveForm: t.ActiveForm})
	}
	return api.Session{
		ID: s.ID, ParentSessionID: s.ParentSessionID, Title: s.Title, TitleIsCustom: s.TitleIsCustom,
		MessageCount: s.MessageCount, PromptTokens: s.PromptTokens, CompletionTokens: s.CompletionTokens,
		LeafMessageID: s.LeafMessageID, WorkingDir: s.WorkingDir, EstimatedUsage: s.EstimatedUsage,
		SummaryMessageID: s.SummaryMessageID, Cost: s.Cost, Todos: todos, Pinned: s.Pinned, PinNote: s.PinNote,
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}
}

// FromSession converts a wire session back.
func FromSession(s api.Session) session.Session {
	var todos []session.Todo
	for _, t := range s.Todos {
		todos = append(todos, session.Todo{Content: t.Content, Status: session.TodoStatus(t.Status), ActiveForm: t.ActiveForm})
	}
	return session.Session{
		ID: s.ID, ParentSessionID: s.ParentSessionID, Title: s.Title, TitleIsCustom: s.TitleIsCustom,
		MessageCount: s.MessageCount, PromptTokens: s.PromptTokens, CompletionTokens: s.CompletionTokens,
		LeafMessageID: s.LeafMessageID, WorkingDir: s.WorkingDir, EstimatedUsage: s.EstimatedUsage,
		SummaryMessageID: s.SummaryMessageID, Cost: s.Cost, Todos: todos, Pinned: s.Pinned, PinNote: s.PinNote,
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}
}

// Message converts a message to its wire form.
func Message(m message.Message) (api.Message, error) {
	parts, err := message.EncodeParts(m.Parts)
	if err != nil {
		return api.Message{}, fmt.Errorf("encode parts of message %s: %w", m.ID, err)
	}
	return api.Message{
		ID: m.ID, Role: string(m.Role), SessionID: m.SessionID, Parts: parts, Model: m.Model,
		Provider: m.Provider, ParentMessageID: m.ParentMessageID, MessageType: string(m.MessageType),
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
	}, nil
}

// FromMessage converts a wire message back.
func FromMessage(m api.Message) (message.Message, error) {
	parts, err := message.DecodeParts(m.Parts)
	if err != nil {
		return message.Message{}, fmt.Errorf("decode parts of message %s: %w", m.ID, err)
	}
	return message.Message{
		ID: m.ID, Role: message.MessageRole(m.Role), SessionID: m.SessionID, Parts: parts, Model: m.Model,
		Provider: m.Provider, ParentMessageID: m.ParentMessageID, MessageType: message.MessageType(m.MessageType),
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
	}, nil
}

// Messages converts a list of messages to wire form.
func Messages(msgs []message.Message) ([]api.Message, error) {
	out := make([]api.Message, 0, len(msgs))
	for _, m := range msgs {
		wire, err := Message(m)
		if err != nil {
			return nil, err
		}
		out = append(out, wire)
	}
	return out, nil
}

// FromMessages converts a list of wire messages back.
func FromMessages(msgs []api.Message) ([]message.Message, error) {
	out := make([]message.Message, 0, len(msgs))
	for _, m := range msgs {
		msg, err := FromMessage(m)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}
