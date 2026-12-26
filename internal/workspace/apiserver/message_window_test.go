package apiserver_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
	"github.com/stretchr/testify/require"
)

func appendMessage(t *testing.T, h *harness, sessionID string, role message.MessageRole, parts ...message.ContentPart) message.Message {
	t.Helper()
	msg, err := h.f.Messages.AppendToLeaf(h.f.Context, sessionID, message.CreateMessageParams{Role: role, Parts: parts})
	require.NoError(t, err)
	return msg
}

// toolOutput is the content of m's only tool result.
func toolOutput(t *testing.T, m api.Message) string {
	t.Helper()
	msg, err := apiconv.FromMessage(m)
	require.NoError(t, err)
	results := msg.ToolResults()
	require.Len(t, results, 1)
	return results[0].Content
}

func TestMessageGetReturnsOneMessageWhole(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	sess := createSession(t, c)
	long := strings.Repeat("x", 10000)
	stored := appendMessage(t, h, sess.ID, message.Tool, message.ToolResult{ToolCallID: "c1", Name: "bash", Content: long})

	var got api.Message
	_, err := c.Call(t.Context(), "message.get", map[string]any{"id": stored.ID}, &got)

	require.NoError(t, err)
	require.Equal(t, stored.ID, got.ID)
	require.Equal(t, sess.ID, got.SessionID)
	output := toolOutput(t, got)
	require.Len(t, output, len(long))
	require.True(t, output == long, "the whole output")
}

func TestMessageGetOfAMissingMessageIsNotFound(t *testing.T) {
	h := start(t, false)

	_, err := h.client("gui").Call(t.Context(), "message.get", map[string]any{"id": "none"}, nil)

	requireReason(t, err, api.ReasonNotFound)
}

// chatTurn appends a turn to the session: a person's message, a bash call,
// its result and the reply.
func chatTurn(t *testing.T, h *harness, sessionID, callID, output string) []message.Message {
	t.Helper()
	return []message.Message{
		appendMessage(t, h, sessionID, message.User, message.TextContent{Text: "do " + callID}),
		appendMessage(t, h, sessionID, message.Assistant,
			message.ToolCall{ID: callID, Name: "bash", Input: "{}", Finished: true},
			message.Finish{Reason: message.FinishReasonToolUse}),
		appendMessage(t, h, sessionID, message.Tool, message.ToolResult{ToolCallID: callID, Name: "bash", Content: output}),
		appendMessage(t, h, sessionID, message.Assistant, message.TextContent{Text: "done"}, message.Finish{Reason: message.FinishReasonEndTurn}),
	}
}

func ids(msgs []message.Message) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.ID)
	}
	return out
}

func wireIDs(msgs []api.Message) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.ID)
	}
	return out
}

func branchWindow(t *testing.T, h *harness, params map[string]any) api.Messages {
	t.Helper()
	var got api.Messages
	_, err := h.client("gui").Call(t.Context(), "message.branch_path", params, &got)
	require.NoError(t, err)
	return got
}

func TestABranchWindowIsTheNewestMessagesOfTheCurrentBranch(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	chatTurn(t, h, sess.ID, "c1", "one")
	chatTurn(t, h, sess.ID, "c2", "two")
	last := chatTurn(t, h, sess.ID, "c3", "three")

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 4})

	require.Equal(t, ids(last), wireIDs(got.Messages))
	require.True(t, got.HasEarlier)
	require.NotEmpty(t, got.Seq)
}

func TestABranchWindowHoldingTheWholeBranchHasNothingEarlier(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	first := chatTurn(t, h, sess.ID, "c1", "one")
	second := chatTurn(t, h, sess.ID, "c2", "two")

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 8})

	require.Equal(t, append(ids(first), ids(second)...), wireIDs(got.Messages))
	require.False(t, got.HasEarlier)
}

func TestPagingABranchWindowBackReturnsThePreviousWindow(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	first := chatTurn(t, h, sess.ID, "c1", "one")
	second := chatTurn(t, h, sess.ID, "c2", "two")
	third := chatTurn(t, h, sess.ID, "c3", "three")
	newest := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 4})

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 4, "before": newest.Messages[0].ID})
	oldest := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 4, "before": got.Messages[0].ID})

	require.Equal(t, ids(third), wireIDs(newest.Messages))
	require.Equal(t, ids(second), wireIDs(got.Messages))
	require.True(t, got.HasEarlier)
	require.Equal(t, ids(first), wireIDs(oldest.Messages))
	require.False(t, oldest.HasEarlier)
}

func TestPagingBeforeTheFirstMessageReturnsNothing(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	first := chatTurn(t, h, sess.ID, "c1", "one")

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 4, "before": first[0].ID})

	require.Empty(t, got.Messages)
	require.False(t, got.HasEarlier)
}

func TestPagingBeforeAMessageOffTheBranchIsABadRequest(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	sess := createSession(t, c)
	other := createSession(t, c)
	chatTurn(t, h, sess.ID, "c1", "one")
	elsewhere := chatTurn(t, h, other.ID, "c2", "two")

	_, err := c.Call(t.Context(), "message.branch_path", map[string]any{"session_id": sess.ID, "limit": 4, "before": elsewhere[1].ID}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}

func TestABranchWindowStartsAtATurnStart(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	chatTurn(t, h, sess.ID, "c1", "one")
	second := chatTurn(t, h, sess.ID, "c2", "two")
	third := chatTurn(t, h, sess.ID, "c3", "three")

	newest := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 6})
	earlier := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 6, "before": newest.Messages[0].ID})

	require.Equal(t, ids(third), wireIDs(newest.Messages))
	require.True(t, newest.HasEarlier)
	require.Equal(t, ids(second), wireIDs(earlier.Messages))
	require.True(t, earlier.HasEarlier)
}

func TestABranchWindowDoesNotStartAtASteerMidRun(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	chatTurn(t, h, sess.ID, "c1", "one")
	appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "go"})
	appendMessage(t, h, sess.ID, message.Assistant,
		message.ToolCall{ID: "c2", Name: "bash", Input: "{}", Finished: true}, message.Finish{Reason: message.FinishReasonToolUse})
	appendMessage(t, h, sess.ID, message.Tool, message.ToolResult{ToolCallID: "c2", Name: "bash", Content: "ok"})
	steer, err := h.f.Messages.AppendToLeaf(h.f.Context, sess.ID, message.CreateMessageParams{
		Role: message.User, MessageType: message.MessageTypeSubagentInjection,
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceHuman, Kind: message.InjectionKindSteer, Text: "also this"}}),
	})
	require.NoError(t, err)
	appendMessage(t, h, sess.ID, message.Assistant, message.TextContent{Text: "done"}, message.Finish{Reason: message.FinishReasonEndTurn})
	last := chatTurn(t, h, sess.ID, "c3", "three")

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 7})

	require.NotContains(t, wireIDs(got.Messages), steer.ID)
	require.Equal(t, ids(last), wireIDs(got.Messages))
}

func TestABranchWindowWithNoTurnStartIsKeptAsRead(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	run := []message.Message{appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "go"})}
	for _, id := range []string{"c1", "c2", "c3"} {
		run = append(run,
			appendMessage(t, h, sess.ID, message.Assistant,
				message.ToolCall{ID: id, Name: "bash", Input: "{}", Finished: true}, message.Finish{Reason: message.FinishReasonToolUse}),
			appendMessage(t, h, sess.ID, message.Tool, message.ToolResult{ToolCallID: id, Name: "bash", Content: "ok"}))
	}

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 4})

	require.Equal(t, ids(run[len(run)-4:]), wireIDs(got.Messages))
	require.True(t, got.HasEarlier)
}

// longRun appends one turn of n bash calls to the session: a person's
// message, then each call and its result.
func longRun(t *testing.T, h *harness, sessionID string, n int) []message.Message {
	t.Helper()
	run := []message.Message{appendMessage(t, h, sessionID, message.User, message.TextContent{Text: "go"})}
	for i := range n {
		id := fmt.Sprintf("c%d", i)
		run = append(run,
			appendMessage(t, h, sessionID, message.Assistant,
				message.ToolCall{ID: id, Name: "bash", Input: "{}", Finished: true}, message.Finish{Reason: message.FinishReasonToolUse}),
			appendMessage(t, h, sessionID, message.Tool, message.ToolResult{ToolCallID: id, Name: "bash", Content: "ok"}))
	}
	return run
}

func TestABranchWindowNeverStartsOnAToolResult(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	run := longRun(t, h, sess.ID, 3)

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 3})
	earlier := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 3, "before": got.Messages[0].ID})

	require.Equal(t, ids(run[len(run)-2:]), wireIDs(got.Messages))
	require.True(t, got.HasEarlier)
	require.Equal(t, ids(run[3:5]), wireIDs(earlier.Messages))
}

func TestABranchWindowDropsLeadingMetadata(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	longRun(t, h, sess.ID, 3)
	_, err := h.f.Messages.AppendToLeaf(h.f.Context, sess.ID, message.CreateMessageParams{
		Role: message.System, MessageType: message.MessageTypeModelChange,
	})
	require.NoError(t, err)
	reply := appendMessage(t, h, sess.ID, message.Assistant, message.TextContent{Text: "done"}, message.Finish{Reason: message.FinishReasonEndTurn})

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 3})

	require.Equal(t, []string{reply.ID}, wireIDs(got.Messages))
}

func TestABranchWindowOfOnlyToolResultsIsKeptAsRead(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	run := longRun(t, h, sess.ID, 2)

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 1})

	require.Equal(t, ids(run[len(run)-1:]), wireIDs(got.Messages))
}

func TestALeadResumedOneMessageAgoKeepsAFullWindow(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	run := longRun(t, h, sess.ID, 4)
	run = append(run, appendMessage(t, h, sess.ID, message.Assistant, message.TextContent{Text: "done"}, message.Finish{Reason: message.FinishReasonEndTurn}))
	resume, err := h.f.Messages.AppendToLeaf(h.f.Context, sess.ID, message.CreateMessageParams{
		Role: message.User, MessageType: message.MessageTypeSubagentInjection,
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, Text: "carry on"}}),
	})
	require.NoError(t, err)
	run = append(run, resume, appendMessage(t, h, sess.ID, message.Assistant, message.TextContent{Text: "on it"}))

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 7})

	require.Equal(t, ids(run[len(run)-7:]), wireIDs(got.Messages))
	require.True(t, got.HasEarlier)
}

func TestABranchWindowPassesOverMetadataWhenFindingATurnStart(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	chatTurn(t, h, sess.ID, "c1", "one")
	appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "go"})
	appendMessage(t, h, sess.ID, message.Assistant,
		message.ToolCall{ID: "c2", Name: "bash", Input: "{}", Finished: true}, message.Finish{Reason: message.FinishReasonToolUse})
	appendMessage(t, h, sess.ID, message.Tool, message.ToolResult{ToolCallID: "c2", Name: "bash", Content: "ok"})
	_, err := h.f.Messages.AppendToLeaf(h.f.Context, sess.ID, message.CreateMessageParams{
		Role: message.System, MessageType: message.MessageTypeModelChange,
	})
	require.NoError(t, err)
	_, err = h.f.Messages.AppendToLeaf(h.f.Context, sess.ID, message.CreateMessageParams{
		Role: message.User, MessageType: message.MessageTypeSubagentInjection,
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceHuman, Kind: message.InjectionKindSteer, Text: "also this"}}),
	})
	require.NoError(t, err)
	appendMessage(t, h, sess.ID, message.Assistant, message.TextContent{Text: "done"}, message.Finish{Reason: message.FinishReasonEndTurn})
	third := chatTurn(t, h, sess.ID, "c3", "three")
	fourth := chatTurn(t, h, sess.ID, "c4", "four")

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 12})

	require.Equal(t, append(ids(third), ids(fourth)...), wireIDs(got.Messages))
}

func TestAResumedLeadsWindowCarriesBothRuns(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	require.NoError(t, h.f.Sessions.CreateSubagentCall(h.f.Context, session.SubagentCall{
		ID: "msg-2$$call-2", SessionID: leadID, Kind: session.SubagentCallResume, Background: true, State: session.SubagentCallRunning,
	}))
	for id, createdAt := range map[string]int64{leadID + "-start": 100, "msg-1$$call-1": 200, "msg-2$$call-2": 300} {
		_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET created_at = ?, cost = 0.25 WHERE id = ?", createdAt, id)
		require.NoError(t, err)
	}
	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET finished_at = 250 WHERE id = ?", "msg-1$$call-1")
	require.NoError(t, err)
	chatTurn(t, h, leadID, "c1", "one")

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 4})

	require.Len(t, got.Runs, 3)
	require.Equal(t, []string{leadID + "-start", "msg-1$$call-1", "msg-2$$call-2"}, []string{got.Runs[0].CallID, got.Runs[1].CallID, got.Runs[2].CallID})
	require.Equal(t, api.LeadRun{CallID: "msg-1$$call-1", Kind: "new", State: "completed", CreatedAt: 200, FinishedAt: 250, Cost: 0.25}, got.Runs[1])
	require.Equal(t, api.LeadRun{CallID: "msg-2$$call-2", Kind: "resume", State: "running", CreatedAt: 300, Cost: 0.25}, got.Runs[2])
}

func TestAWholeBranchReadCarriesNoRuns(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	turn := chatTurn(t, h, leadID, "c1", "one")

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "leaf_id": turn[3].ID})

	require.Len(t, got.Messages, 4)
	require.Empty(t, got.Runs)
}

func TestABranchWindowTrimsLongToolOutputs(t *testing.T) {
	tests := map[string]struct {
		output      string
		wantOutput  string
		wantTrimmed bool
	}{
		"long":                  {output: strings.Repeat("x", 5000), wantOutput: strings.Repeat("x", 4096), wantTrimmed: true},
		"at the cap":            {output: strings.Repeat("x", 4096), wantOutput: strings.Repeat("x", 4096)},
		"cut mid-character":     {output: strings.Repeat("x", 4095) + "é" + "yz", wantOutput: strings.Repeat("x", 4095), wantTrimmed: true},
		"cut after a character": {output: strings.Repeat("x", 4094) + "é" + "yz", wantOutput: strings.Repeat("x", 4094) + "é", wantTrimmed: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := start(t, false)
			sess := createSession(t, h.client("gui"))
			chatTurn(t, h, sess.ID, "c1", tc.output)

			got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 4})

			require.Len(t, got.Messages, 4)
			output := toolOutput(t, got.Messages[2])
			require.Len(t, output, len(tc.wantOutput))
			require.True(t, output == tc.wantOutput, "the output cut at the cap")
			require.Equal(t, tc.wantTrimmed, got.Messages[2].Trimmed)
			require.False(t, got.Messages[1].Trimmed)
		})
	}
}

func TestAWholeBranchReadKeepsLongToolOutputs(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	long := strings.Repeat("x", 5000)
	turn := chatTurn(t, h, sess.ID, "c1", long)

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "leaf_id": turn[3].ID})

	require.Len(t, toolOutput(t, got.Messages[2]), len(long))
	require.False(t, got.Messages[2].Trimmed)
}

func TestABranchWindowTrimsEachLongToolOutputOfAMessage(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "go"})
	appendMessage(t, h, sess.ID, message.Assistant,
		message.ToolCall{ID: "c1", Name: "bash", Input: "{}", Finished: true},
		message.ToolCall{ID: "c2", Name: "bash", Input: "{}", Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse})
	appendMessage(t, h, sess.ID, message.Tool,
		message.ToolResult{ToolCallID: "c1", Name: "bash", Content: "short"},
		message.ToolResult{ToolCallID: "c2", Name: "bash", Content: strings.Repeat("x", 5000)})

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 3})

	require.Len(t, got.Messages, 3)
	msg, err := apiconv.FromMessage(got.Messages[2])
	require.NoError(t, err)
	results := msg.ToolResults()
	require.Len(t, results, 2)
	require.Equal(t, "short", results[0].Content)
	require.Len(t, results[1].Content, 4096)
	require.True(t, got.Messages[2].Trimmed)
}

func TestABranchWindowHoldsAtMostFiveHundredMessages(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	for range 502 {
		appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "go"})
	}

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 1000})

	require.Len(t, got.Messages, 500)
	require.True(t, got.HasEarlier)
}

func TestABranchWindowEndsAtTheLeafAsked(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	chatTurn(t, h, sess.ID, "c1", "one")
	second := chatTurn(t, h, sess.ID, "c2", "two")
	chatTurn(t, h, sess.ID, "c3", "three")

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "leaf_id": second[3].ID, "limit": 4})

	require.Equal(t, ids(second), wireIDs(got.Messages))
	require.True(t, got.HasEarlier)
}
