package apiclient

import (
	"encoding/json"
	"fmt"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// Transcript applies message events to a set of messages, as a client's
// store does. It is not safe for concurrent use.
type Transcript struct {
	Messages map[string]message.Message
	// Order lists message IDs in the order they were first seen.
	Order []string
}

// NewTranscript returns a transcript holding msgs.
func NewTranscript(msgs []message.Message) *Transcript {
	t := &Transcript{Messages: map[string]message.Message{}}
	for _, m := range msgs {
		t.put(m)
	}
	return t
}

func (t *Transcript) put(m message.Message) {
	if _, ok := t.Messages[m.ID]; !ok {
		t.Order = append(t.Order, m.ID)
	}
	t.Messages[m.ID] = m
}

// Apply applies one event. It returns the ID of a message the client must
// refetch because an append didn't line up with what it holds, or "".
// Events that aren't about messages are ignored.
func (t *Transcript) Apply(ev api.Event) (refetch string, err error) {
	switch ev.Type {
	case api.EventMessageCreated, api.EventMessageUpdated:
		var wire api.Message
		if err := json.Unmarshal(ev.Data, &wire); err != nil {
			return "", fmt.Errorf("decode %s: %w", ev.Type, err)
		}
		m, err := apiconv.FromMessage(wire)
		if err != nil {
			return "", err
		}
		t.put(m)
	case api.EventMessageDeleted:
		var wire api.Message
		if err := json.Unmarshal(ev.Data, &wire); err != nil {
			return "", fmt.Errorf("decode %s: %w", ev.Type, err)
		}
		delete(t.Messages, wire.ID)
	case api.EventMessageAppend:
		var a api.PartAppend
		if err := json.Unmarshal(ev.Data, &a); err != nil {
			return "", fmt.Errorf("decode %s: %w", ev.Type, err)
		}
		m, ok := t.Messages[a.MessageID]
		if !ok || !appendPart(&m, a) {
			return a.MessageID, nil
		}
		t.Messages[a.MessageID] = m
	}
	return "", nil
}

// appendPart applies a to m's part, if that part holds exactly a.Offset
// bytes of streaming text.
func appendPart(m *message.Message, a api.PartAppend) bool {
	if a.Part < 0 || a.Part >= len(m.Parts) {
		return false
	}
	parts := append([]message.ContentPart(nil), m.Parts...)
	switch p := parts[a.Part].(type) {
	case message.TextContent:
		if len(p.Text) != a.Offset {
			return false
		}
		p.Text += a.Text
		parts[a.Part] = p
	case message.ReasoningContent:
		if len(p.Thinking) != a.Offset {
			return false
		}
		p.Thinking += a.Text
		parts[a.Part] = p
	case message.ToolCall:
		if len(p.Input) != a.Offset {
			return false
		}
		p.Input += a.Text
		parts[a.Part] = p
	default:
		return false
	}
	m.Parts = parts
	return true
}
