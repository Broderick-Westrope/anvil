package model

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func TestPromptHistorySkipsWorkflowTurns(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{"session": true, "working directory": false}
	for name, inSession := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUIFixture(t)
			if !inSession {
				f.u.session = nil
			}
			user := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "mine"}}}
			turn := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "<workflow_turn command=\"/demo\">\nengine\n</workflow_turn>"}}}
			f.ws.history = []message.Message{turn, user}

			msg := f.u.loadPromptHistory()()
			want := promptHistoryLoadedMsg{messages: []message.Message{user}}
			if inSession {
				want.sessionID = "sess-1"
			}
			require.Equal(t, want, msg)
			f.u.Update(msg)
			require.Len(t, f.u.promptHistory.messages, 1)
			require.Equal(t, "mine", f.u.promptHistory.messages[0].text)
		})
	}
}

func TestPromptHistorySkipsJobNotices(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	user := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "/greet Bob"}}}
	notice := message.Message{Role: message.User, MessageType: message.MessageTypeJobEvent, Parts: []message.ContentPart{message.TextContent{Text: "<system_reminder>\nBackground subagent results\n</system_reminder>"}}}
	f.ws.history = []message.Message{notice, user}

	msg := f.u.loadPromptHistory()()
	require.Equal(t, promptHistoryLoadedMsg{messages: []message.Message{user}, sessionID: "sess-1"}, msg)
}
