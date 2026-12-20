package chat

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

func assistantMessage(text string, finish *message.Finish, extra ...message.ContentPart) *message.Message {
	parts := []message.ContentPart{message.TextContent{Text: text}}
	parts = append(parts, extra...)
	if finish != nil {
		parts = append(parts, *finish)
	}
	return &message.Message{ID: "m", Role: message.Assistant, Parts: parts}
}

func finish(reason message.FinishReason) *message.Finish {
	return &message.Finish{Reason: reason}
}

// TestFinalAnswerRendersLikeNarration pins that the reply ending a turn
// carries no marker of its own: the turn fold already sets it apart, so it
// renders exactly as narration before a tool call does.
func TestFinalAnswerRendersLikeNarration(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := "## Summary\n\nChanged the renderer.\n\n- one\n- two"
	final := NewAssistantMessageItem(&sty, assistantMessage(text, finish(message.FinishReasonEndTurn)))
	interim := NewAssistantMessageItem(&sty, assistantMessage(text, finish(message.FinishReasonToolUse)))

	require.Equal(t, interim.Render(60), final.Render(60))
}
