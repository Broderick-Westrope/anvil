package apiserver

import (
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/journal"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
)

// BenchmarkRecorderStreamingFlush measures what the tap adds to each
// streaming flush of a long reply: one append per flush, on a message that
// already holds earlier parts and a large text part.
func BenchmarkRecorderStreamingFlush(b *testing.B) {
	r := newRecorder(journal.New(64 << 20))
	msg := message.Message{ID: "m", SessionID: "s", Role: message.Assistant, Parts: []message.ContentPart{
		message.ReasoningContent{Thinking: strings.Repeat("t", 4000)},
		message.ToolCall{ID: "c", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
		message.TextContent{Text: strings.Repeat("x", 20000)},
	}}
	chunk := strings.Repeat("y", 60)
	b.ResetTimer()
	for i := range b.N {
		text := msg.Parts[2].(message.TextContent)
		text.Text += chunk
		msg.Parts[2] = text
		msg.Revision = uint64(i + 1)
		r.message(pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: msg})
	}
}
