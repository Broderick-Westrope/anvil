package chat

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func TestStartsTurnMatchesTheMessageRule(t *testing.T) {
	t.Parallel()
	user := message.Message{ID: "u", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "do it"}}}
	steer := message.Message{
		ID: "s", Role: message.User, MessageType: message.MessageTypeSubagentInjection,
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceHuman, Kind: message.InjectionKindSteer, Text: "also this"}}),
	}
	retry := message.Message{
		ID: "r", Role: message.User,
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceHarness, Kind: message.InjectionKindRetry, Attempt: 1, MaxAttempts: 3}}),
	}
	notice := message.Message{ID: "n", Role: message.User, MessageType: message.MessageTypeJobEvent, Parts: []message.ContentPart{message.TextContent{Text: "- Job 019 exited"}}}
	summary := message.Message{ID: "b", Role: message.User, MessageType: message.MessageTypeBranchSummary, Parts: []message.ContentPart{message.BranchSummaryContent{Summary: "did it"}}}
	workflow := message.Message{ID: "w", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: `<workflow_turn command="ship">go</workflow_turn>`}}}
	assistant := func(id string, reason message.FinishReason, calls ...string) message.Message {
		msg := message.Message{ID: id, Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "on it"}}}
		for _, c := range calls {
			msg.Parts = append(msg.Parts, message.ToolCall{ID: c, Name: "bash", Input: "{}", Finished: true})
		}
		if reason != "" {
			msg.Parts = append(msg.Parts, message.Finish{Reason: reason})
		}
		return msg
	}
	compaction := assistant("c", message.FinishReasonEndTurn)
	compaction.MessageType = message.MessageTypeCompaction
	toolUse := assistant("a", message.FinishReasonToolUse, "c1")
	tool := message.Message{ID: "t", Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "c1", Content: "ok"}}}
	all := map[string]message.Message{
		"user": user, "steer": steer, "retry": retry, "notice": notice, "summary": summary, "workflow": workflow,
		"compaction": compaction, "tool use": toolUse, "tool": tool,
		"reply":          assistant("a", message.FinishReasonEndTurn),
		"streaming":      assistant("a", ""),
		"error":          assistant("a", message.FinishReasonError),
		"bare tool use":  assistant("a", message.FinishReasonToolUse),
		"cancelled call": assistant("a", message.FinishReasonCanceled, "c1"),
	}
	sty := newTurnBuilder().sty
	items := func(msg message.Message) []MessageItem {
		results := BuildToolResultMap([]*message.Message{&tool})
		return ExtractMessageItems(sty, &msg, results, ToolItemOptions{}, nil)
	}

	for prevName, prev := range all {
		for curName, cur := range all {
			prevItems := items(prev)
			if prev.Role == message.Tool {
				prevItems = items(toolUse)
			}
			curItems := items(cur)
			if len(curItems) == 0 {
				continue
			}
			ui := startsTurn(prevItems[len(prevItems)-1], curItems[0])
			require.Equal(t, ui, message.StartsTurn(prev, cur), "%s after %s", curName, prevName)
		}
	}
}
