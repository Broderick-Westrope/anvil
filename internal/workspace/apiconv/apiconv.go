// Package apiconv converts between Anvil's internal types and the wire
// types of package api, in both directions: the server converts what it
// sends and the Go client converts back, so the TUI keeps its own types.
package apiconv

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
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

// PermissionRequest converts a permission prompt to its wire form. Params
// is the tool's own parameters struct, encoded as JSON.
func PermissionRequest(p permission.PermissionRequest) api.PermissionRequest {
	return api.PermissionRequest{
		ID: p.ID, SessionID: p.SessionID, RootSessionID: p.RootSessionID, ToolCallID: p.ToolCallID, ToolName: p.ToolName,
		Description: p.Description, Action: p.Action, Params: rawJSON(p.Params), Path: p.Path,
		Input: p.Input, InputSegments: p.InputSegments, BouncerNote: p.BouncerNote,
		Bouncer: rawJSON(p.Bouncer), Review: rawJSON(p.Review), CreatedAt: p.CreatedAt, ConfirmRule: p.ConfirmRule,
	}
}

// rawJSON encodes v, or returns nil for a nil value or one that fails to
// encode; these fields are display-only.
func rawJSON(v any) json.RawMessage {
	if v == nil || reflect.ValueOf(v).Kind() == reflect.Pointer && reflect.ValueOf(v).IsNil() {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

// QueuedInput converts a queued prompt to its wire form.
func QueuedInput(in agent.QueuedInput) api.QueuedInput {
	atts := make([]api.Attachment, 0, len(in.Attachments))
	for _, a := range in.Attachments {
		atts = append(atts, api.Attachment{FilePath: a.FilePath, FileName: a.FileName, MimeType: a.MimeType, Content: a.Content})
	}
	return api.QueuedInput{Text: in.Text, Attachments: atts, Skills: in.Skills, EndsEdit: in.EndsEdit, Forwarded: in.Forwarded, Untyped: in.Untyped}
}

// FromQueuedInput converts a wire prompt back.
func FromQueuedInput(in api.QueuedInput) agent.QueuedInput {
	var atts []message.Attachment
	for _, a := range in.Attachments {
		atts = append(atts, message.Attachment{FilePath: a.FilePath, FileName: a.FileName, MimeType: a.MimeType, Content: a.Content})
	}
	return agent.QueuedInput{Text: in.Text, Attachments: atts, Skills: in.Skills, EndsEdit: in.EndsEdit, Forwarded: in.Forwarded, Untyped: in.Untyped}
}

// QueuedItems converts a session's queue to wire form.
func QueuedItems(items []agent.QueuedItem) []api.QueuedItem {
	out := make([]api.QueuedItem, 0, len(items))
	for _, it := range items {
		out = append(out, api.QueuedItem{ID: it.ID, Input: QueuedInput(it.Input)})
	}
	return out
}

// FromQueuedItems converts a wire queue back.
func FromQueuedItems(items []api.QueuedItem) []agent.QueuedItem {
	var out []agent.QueuedItem
	for _, it := range items {
		out = append(out, agent.QueuedItem{ID: it.ID, Input: FromQueuedInput(it.Input)})
	}
	return out
}
