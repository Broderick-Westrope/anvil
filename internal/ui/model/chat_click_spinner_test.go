package model

import (
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/stretchr/testify/require"
)

// TestChatClickOnSpinnerKeepsHeight checks that clicking an assistant
// message that is only a spinner doesn't grow it. The click starts a
// selection, and highlighting the message's empty content used to draw a
// blank row plus the gap to the spinner above it.
func TestChatClickOnSpinnerKeepsHeight(t *testing.T) {
	t.Parallel()

	tests := map[string][]message.ContentPart{
		"thinking": {
			message.ReasoningContent{Thinking: "still reasoning", StartedAt: 1},
		},
		"generating": nil,
	}
	for name, parts := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			com := common.DefaultCommon(nil)
			user := chat.NewUserMessageItem(com.Styles, &message.Message{
				ID:    "u1",
				Role:  message.User,
				Parts: []message.ContentPart{message.TextContent{Text: "hi"}},
			}, nil)
			assistant := chat.NewAssistantMessageItem(com.Styles, &message.Message{
				ID:    "a1",
				Role:  message.Assistant,
				Parts: parts,
			})

			c := NewChat(com)
			c.SetSize(80, 20)
			c.SetMessages(user, assistant)
			before := lipgloss.Height(c.list.Render())

			clicked := false
			for y := range 20 {
				if idx, _ := c.list.ItemIndexAtPosition(5, y); idx == 1 {
					c.HandleMouseDown(5, y)
					c.HandleMouseUp(5, y)
					clicked = true
					break
				}
			}
			require.True(t, clicked, "spinner row not found")

			require.Equal(t, before, lipgloss.Height(c.list.Render()))
		})
	}
}
