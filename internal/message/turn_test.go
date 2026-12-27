package message_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func turnUser() message.Message {
	return message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "do it"}}}
}

func turnSteer() message.Message {
	return message.Message{
		Role: message.User, MessageType: message.MessageTypeSubagentInjection,
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceHuman, Kind: message.InjectionKindSteer, Text: "also this"}}),
	}
}

func turnRetry() message.Message {
	return message.Message{
		Role:  message.User,
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceHarness, Kind: message.InjectionKindRetry, Attempt: 1, MaxAttempts: 3}}),
	}
}

func turnNotice() message.Message {
	return message.Message{Role: message.User, MessageType: message.MessageTypeJobEvent, Parts: []message.ContentPart{message.TextContent{Text: "- Job 019 exited"}}}
}

func turnBranchSummary() message.Message {
	return message.Message{Role: message.User, MessageType: message.MessageTypeBranchSummary, Parts: []message.ContentPart{message.BranchSummaryContent{Summary: "did it"}}}
}

func turnAssistant(reason message.FinishReason, calls ...string) message.Message {
	msg := message.Message{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "on it"}}}
	for _, id := range calls {
		msg.Parts = append(msg.Parts, message.ToolCall{ID: id, Name: "bash", Finished: true})
	}
	if reason != "" {
		msg.Parts = append(msg.Parts, message.Finish{Reason: reason})
	}
	return msg
}

func turnCompaction() message.Message {
	msg := turnAssistant(message.FinishReasonEndTurn)
	msg.MessageType = message.MessageTypeCompaction
	return msg
}

func turnTool() message.Message {
	return message.Message{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "c1", Content: "ok"}}}
}

func turnModelChange() message.Message {
	return message.Message{Role: message.System, MessageType: message.MessageTypeModelChange}
}

func TestStartsTurn(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		prev, cur message.Message
		want      bool
	}{
		"a person's message after a reply":             {prev: turnAssistant(message.FinishReasonEndTurn), cur: turnUser(), want: true},
		"a person's message mid-run":                   {prev: turnAssistant(message.FinishReasonToolUse, "c1"), cur: turnUser(), want: true},
		"a branch summary":                             {prev: turnTool(), cur: turnBranchSummary(), want: true},
		"a compaction":                                 {prev: turnTool(), cur: turnCompaction(), want: true},
		"an assistant message":                         {prev: turnUser(), cur: turnAssistant(message.FinishReasonEndTurn), want: false},
		"a tool result":                                {prev: turnAssistant(message.FinishReasonToolUse, "c1"), cur: turnTool(), want: false},
		"a metadata entry":                             {prev: turnAssistant(message.FinishReasonEndTurn), cur: turnModelChange(), want: false},
		"a steer after a reply":                        {prev: turnAssistant(message.FinishReasonEndTurn), cur: turnSteer(), want: true},
		"a steer after a tool use":                     {prev: turnAssistant(message.FinishReasonToolUse), cur: turnSteer(), want: false},
		"a steer after a tool result":                  {prev: turnTool(), cur: turnSteer(), want: false},
		"a steer after a person's message":             {prev: turnUser(), cur: turnSteer(), want: false},
		"a steer after another injected message":       {prev: turnNotice(), cur: turnSteer(), want: false},
		"a steer after a branch summary":               {prev: turnBranchSummary(), cur: turnSteer(), want: false},
		"a steer after a compaction":                   {prev: turnCompaction(), cur: turnSteer(), want: true},
		"a steer after a streaming reply":              {prev: turnAssistant(""), cur: turnSteer(), want: true},
		"a steer after a cancelled call":               {prev: turnAssistant(message.FinishReasonCanceled, "c1"), cur: turnSteer(), want: false},
		"a steer after a metadata entry":               {prev: turnModelChange(), cur: turnSteer(), want: true},
		"a steer first":                                {prev: message.Message{}, cur: turnSteer(), want: true},
		"a retry carried in a plain message, mid-run":  {prev: turnTool(), cur: turnRetry(), want: false},
		"a retry carried in a plain message, run over": {prev: turnAssistant(message.FinishReasonError), cur: turnRetry(), want: true},
		"a job event after a reply":                    {prev: turnAssistant(message.FinishReasonEndTurn), cur: turnNotice(), want: true},
		"a job event mid-run":                          {prev: turnAssistant(message.FinishReasonToolUse, "c1"), cur: turnNotice(), want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, message.StartsTurn(tc.prev, tc.cur))
		})
	}
}

func TestStartsTurnSharedCases(t *testing.T) {
	t.Parallel()

	type storedMessage struct {
		Role        message.MessageRole `json:"role"`
		MessageType message.MessageType `json:"message_type"`
		Parts       json.RawMessage     `json:"parts"`
	}
	data, err := os.ReadFile("testdata/turn_starts.json")
	require.NoError(t, err)
	var cases []struct {
		Name string        `json:"name"`
		Prev storedMessage `json:"prev"`
		Cur  storedMessage `json:"cur"`
		Want bool          `json:"want"`
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	require.Len(t, cases, 11)

	decode := func(t *testing.T, stored storedMessage) message.Message {
		t.Helper()
		parts, err := message.DecodeParts(stored.Parts)
		require.NoError(t, err)
		var raw []json.RawMessage
		require.NoError(t, json.Unmarshal(stored.Parts, &raw))
		require.Len(t, parts, len(raw), "every part in the case decodes")
		return message.Message{Role: stored.Role, MessageType: stored.MessageType, Parts: parts}
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.Want, message.StartsTurn(decode(t, tc.Prev), decode(t, tc.Cur)))
		})
	}
}
