package apiserver_test

import (
	"encoding/json"
	"fmt"
	"slices"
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
	require.Equal(t, api.LeadRun{CallID: "msg-1$$call-1", Kind: "new", State: "completed", CreatedAt: 200, FinishedAt: 250, Cost: 0.25, OpenedBy: "chief"}, got.Runs[1])
	require.Equal(t, api.LeadRun{CallID: "msg-2$$call-2", Kind: "resume", State: "running", CreatedAt: 300, Cost: 0.25, OpenedBy: "chief"}, got.Runs[2])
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

func resumedLead(t *testing.T, h *harness, resumes ...string) string {
	t.Helper()
	f := h.f
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-0$$call-0", h.chiefID, "Fix the leak")
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: h.chiefID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: h.chiefID}, session.SubagentCall{ID: lead.ID, SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	for i, id := range resumes {
		require.NoError(t, f.Sessions.CreateSubagentCall(f.Context, session.SubagentCall{
			ID: id, SessionID: lead.ID, Kind: session.SubagentCallResume, Background: true, State: session.SubagentCallCompleted,
		}))
		_, err = f.Conn.ExecContext(f.Context, "UPDATE subagent_calls SET created_at = created_at + ? WHERE id = ?", i+1, id)
		require.NoError(t, err)
	}
	return lead.ID
}

func appendInjection(t *testing.T, h *harness, sessionID string, inj message.InjectionContent) message.Message {
	t.Helper()
	msg, err := h.f.Messages.AppendToLeaf(h.f.Context, sessionID, message.CreateMessageParams{
		Role: message.User, MessageType: message.MessageTypeSubagentInjection, Parts: message.InjectionParts([]message.InjectionContent{inj}),
	})
	require.NoError(t, err)
	return msg
}

func callIDs(msgs []api.Message) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.CallID)
	}
	return out
}

func TestABranchWindowNamesTheRunOfEachMessage(t *testing.T) {
	h := startChief(t)
	leadID := resumedLead(t, h, "msg-2$$call-2", "msg-3$$call-3")
	toolStep := func(id string) {
		appendMessage(t, h, leadID, message.Assistant,
			message.ToolCall{ID: id, Name: "bash", Input: "{}", Finished: true}, message.Finish{Reason: message.FinishReasonToolUse})
		appendMessage(t, h, leadID, message.Tool, message.ToolResult{ToolCallID: id, Name: "bash", Content: "ok"})
	}
	end := func() message.Message {
		return appendMessage(t, h, leadID, message.Assistant, message.TextContent{Text: "done"}, message.Finish{Reason: message.FinishReasonEndTurn})
	}
	appendMessage(t, h, leadID, message.User, message.TextContent{Text: "go"})
	toolStep("c1")
	end()
	appendInjection(t, h, leadID, message.InjectionContent{Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-2$$call-2"})
	toolStep("c2")
	appendInjection(t, h, leadID, message.InjectionContent{Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-9$$stray"})
	toolStep("c3")
	beforeResume := end()
	appendInjection(t, h, leadID, message.InjectionContent{Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-3$$call-3"})
	toolStep("c4")
	end()
	run1 := []string{leadID, leadID, leadID, leadID}
	run2 := []string{"msg-2$$call-2", "msg-2$$call-2", "msg-2$$call-2", "msg-2$$call-2", "msg-2$$call-2", "msg-2$$call-2", "msg-2$$call-2"}
	run3 := []string{"msg-3$$call-3", "msg-3$$call-3", "msg-3$$call-3", "msg-3$$call-3"}

	whole := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 100})
	midRun2 := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 3, "before": whole.Messages[11].ID})

	require.Equal(t, slices.Concat(run1, run2, run3), callIDs(whole.Messages))
	require.Equal(t, beforeResume.ID, midRun2.Messages[2].ID)
	require.Equal(t, run2[:3], callIDs(midRun2.Messages))
}

func TestABranchWindowOfASessionWithNoRunsNamesNone(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	chatTurn(t, h, sess.ID, "c1", "one")

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 4})

	require.Equal(t, []string{"", "", "", ""}, callIDs(got.Messages))
}

func TestABranchWindowTrimsBulkyToolParts(t *testing.T) {
	bigInput := `{"content":"` + strings.Repeat("x", 4097-len(`{"content":""}`)) + `"}`
	capInput := `{"content":"` + strings.Repeat("x", 4096-len(`{"content":""}`)) + `"}`
	tests := map[string]struct {
		call        message.ToolCall
		result      message.ToolResult
		wantCall    message.ToolCall
		wantResult  message.ToolResult
		wantTrimmed bool
	}{
		"image data": {
			result:      message.ToolResult{Data: "aGVsbG8=", MIMEType: "image/png"},
			wantResult:  message.ToolResult{MIMEType: "image/png"},
			wantTrimmed: true,
		},
		"large metadata": {
			result:      message.ToolResult{Metadata: `{"diff":"` + strings.Repeat("x", 1025-len(`{"diff":""}`)) + `"}`},
			wantResult:  message.ToolResult{},
			wantTrimmed: true,
		},
		"metadata at the cap": {
			result:     message.ToolResult{Metadata: `{"diff":"` + strings.Repeat("x", 1024-len(`{"diff":""}`)) + `"}`},
			wantResult: message.ToolResult{Metadata: `{"diff":"` + strings.Repeat("x", 1024-len(`{"diff":""}`)) + `"}`},
		},
		"large input": {
			call:        message.ToolCall{Input: bigInput},
			wantCall:    message.ToolCall{Input: `{"content":"` + strings.Repeat("x", 512) + `"}`},
			wantTrimmed: true,
		},
		"large input that isn't an object": {
			call:        message.ToolCall{Input: `"` + strings.Repeat("x", 4096) + `"`},
			wantCall:    message.ToolCall{Input: "{}"},
			wantTrimmed: true,
		},
		"large null input": {
			call:        message.ToolCall{Input: "null" + strings.Repeat(" ", 4096)},
			wantCall:    message.ToolCall{Input: "{}"},
			wantTrimmed: true,
		},
		"large input with an array at the field cap": {
			call:        message.ToolCall{Input: `{"a":["` + strings.Repeat("y", 508) + `"],"b":"` + strings.Repeat("x", 4096) + `"}`},
			wantCall:    message.ToolCall{Input: `{"a":["` + strings.Repeat("y", 508) + `"],"b":"` + strings.Repeat("x", 512) + `"}`},
			wantTrimmed: true,
		},
		"large input with an escaped string at the field cap": {
			call:        message.ToolCall{Input: `{"a":"` + strings.Repeat("y", 511) + `\u0041","b":"` + strings.Repeat("x", 4096) + `"}`},
			wantCall:    message.ToolCall{Input: `{"a":"` + strings.Repeat("y", 511) + `\u0041","b":"` + strings.Repeat("x", 512) + `"}`},
			wantTrimmed: true,
		},
		"input at the cap": {
			call:     message.ToolCall{Input: capInput},
			wantCall: message.ToolCall{Input: capInput},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := start(t, false)
			sess := createSession(t, h.client("gui"))
			appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "go"})
			call := tc.call
			call.ID, call.Name, call.Finished = "c1", "write", true
			if call.Input == "" {
				call.Input = "{}"
			}
			result := tc.result
			result.ToolCallID, result.Name, result.Content = "c1", "write", "ok"
			appendMessage(t, h, sess.ID, message.Assistant, call, message.Finish{Reason: message.FinishReasonToolUse})
			appendMessage(t, h, sess.ID, message.Tool, result)

			got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 3})

			require.Len(t, got.Messages, 3)
			wantCall := tc.wantCall
			wantCall.ID, wantCall.Name, wantCall.Finished = "c1", "write", true
			if wantCall.Input == "" {
				wantCall.Input = "{}"
			}
			wantResult := tc.wantResult
			wantResult.ToolCallID, wantResult.Name, wantResult.Content = "c1", "write", "ok"
			assistant, err := apiconv.FromMessage(got.Messages[1])
			require.NoError(t, err)
			tool, err := apiconv.FromMessage(got.Messages[2])
			require.NoError(t, err)
			require.Equal(t, []message.ToolCall{wantCall}, assistant.ToolCalls())
			require.Equal(t, []message.ToolResult{wantResult}, tool.ToolResults())
			require.Equal(t, tc.wantTrimmed, got.Messages[1].Trimmed || got.Messages[2].Trimmed)
		})
	}
}

func TestABranchWindowEmptiesReasoningAndBinaryPartsInPlace(t *testing.T) {
	tests := map[string]struct {
		part message.ContentPart
		want message.ContentPart
	}{
		"reasoning": {
			part: message.ReasoningContent{Thinking: "mull it over", Signature: "sig", ThoughtSignature: "thought", StartedAt: 3, FinishedAt: 4},
			want: message.ReasoningContent{StartedAt: 3, FinishedAt: 4},
		},
		"binary": {
			part: message.BinaryContent{Path: "shot.png", MIMEType: "image/png", Data: []byte("png")},
			want: message.BinaryContent{Path: "shot.png", MIMEType: "image/png"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := start(t, false)
			sess := createSession(t, h.client("gui"))
			appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "go"})
			appendMessage(t, h, sess.ID, message.Assistant, tc.part, message.TextContent{Text: "done"}, message.Finish{Reason: message.FinishReasonEndTurn})

			got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 2})

			require.Len(t, got.Messages, 2)
			msg, err := apiconv.FromMessage(got.Messages[1])
			require.NoError(t, err)
			require.Equal(t, []message.ContentPart{tc.want, message.TextContent{Text: "done"}, message.Finish{Reason: message.FinishReasonEndTurn}}, msg.Parts)
			require.False(t, got.Messages[1].Trimmed)
		})
	}
}

func TestABranchWindowKeepsTheShortFieldsOfALargeInput(t *testing.T) {
	big := strings.Repeat("x", 5000)
	tests := map[string]struct {
		tool  string
		input map[string]any
		want  map[string]any
	}{
		"write": {
			tool:  "write",
			input: map[string]any{"file_path": "/src/tally/main.go", "content": big},
			want:  map[string]any{"file_path": "/src/tally/main.go", "content": strings.Repeat("x", 512)},
		},
		"task": {
			tool:  "task",
			input: map[string]any{"description": "Fix the leak", "subagent_type": "fixer", "prompt": big, "run_in_background": true},
			want:  map[string]any{"description": "Fix the leak", "subagent_type": "fixer", "prompt": strings.Repeat("x", 512), "run_in_background": true},
		},
		"ask_chief": {
			tool:  "ask_chief",
			input: map[string]any{"question": "Which branch?", "context": big},
			want:  map[string]any{"question": "Which branch?", "context": strings.Repeat("x", 512)},
		},
		"ask_chief's long question": {
			tool:  "ask_chief",
			input: map[string]any{"question": big, "context": big},
			want:  map[string]any{"question": big, "context": strings.Repeat("x", 512)},
		},
		"another tool's question": {
			tool:  "custom",
			input: map[string]any{"question": big},
			want:  map[string]any{"question": strings.Repeat("x", 512)},
		},
		"multiedit": {
			tool:  "multiedit",
			input: map[string]any{"file_path": "/src/ferry/dock.go", "edits": []any{map[string]any{"old_string": big, "new_string": "y"}}},
			want:  map[string]any{"file_path": "/src/ferry/dock.go", "edits": []any{}},
		},
		"long object": {
			tool:  "custom",
			input: map[string]any{"name": "tidepool", "options": map[string]any{"body": big}},
			want:  map[string]any{"name": "tidepool", "options": map[string]any{}},
		},
		"short array and object": {
			tool:  "custom",
			input: map[string]any{"tags": []any{"a"}, "options": map[string]any{"n": 1.0}, "body": big},
			want:  map[string]any{"tags": []any{"a"}, "options": map[string]any{"n": 1.0}, "body": strings.Repeat("x", 512)},
		},
		"string cut mid-character": {
			tool:  "write",
			input: map[string]any{"content": strings.Repeat("x", 511) + "é" + big},
			want:  map[string]any{"content": strings.Repeat("x", 511)},
		},
		"string cut after a character": {
			tool:  "write",
			input: map[string]any{"content": strings.Repeat("x", 510) + "é" + big},
			want:  map[string]any{"content": strings.Repeat("x", 510) + "é"},
		},
		"string at the cut": {
			tool:  "write",
			input: map[string]any{"file_path": strings.Repeat("y", 512), "content": big},
			want:  map[string]any{"file_path": strings.Repeat("y", 512), "content": strings.Repeat("x", 512)},
		},
		"markup": {
			tool:  "write",
			input: map[string]any{"file_path": "<a & b>", "content": big},
			want:  map[string]any{"file_path": "<a & b>", "content": strings.Repeat("x", 512)},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := start(t, false)
			sess := createSession(t, h.client("gui"))
			var input strings.Builder
			enc := json.NewEncoder(&input)
			enc.SetEscapeHTML(false)
			require.NoError(t, enc.Encode(tc.input))
			appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "go"})
			appendMessage(t, h, sess.ID, message.Assistant,
				message.ToolCall{ID: "c1", Name: tc.tool, Input: input.String(), Finished: true}, message.Finish{Reason: message.FinishReasonToolUse})

			got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "limit": 2})

			require.Len(t, got.Messages, 2)
			require.True(t, got.Messages[1].Trimmed)
			assistant, err := apiconv.FromMessage(got.Messages[1])
			require.NoError(t, err)
			calls := assistant.ToolCalls()
			require.Len(t, calls, 1)
			require.NotContains(t, calls[0].Input, `\u003c`)
			var gotInput map[string]any
			require.NoError(t, json.Unmarshal([]byte(calls[0].Input), &gotInput))
			require.Equal(t, tc.want, gotInput)
		})
	}
}

func TestAWholeBranchReadKeepsBulkyToolParts(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("gui"))
	input := `{"content":"` + strings.Repeat("x", 5000) + `"}`
	metadata := `{"diff":"` + strings.Repeat("x", 2000) + `"}`
	appendMessage(t, h, sess.ID, message.Assistant,
		message.ToolCall{ID: "c1", Name: "write", Input: input, Finished: true}, message.Finish{Reason: message.FinishReasonToolUse})
	last := appendMessage(t, h, sess.ID, message.Tool, message.ToolResult{ToolCallID: "c1", Name: "write", Content: "ok", Data: "aGVsbG8=", Metadata: metadata})

	got := branchWindow(t, h, map[string]any{"session_id": sess.ID, "leaf_id": last.ID})

	assistant, err := apiconv.FromMessage(got.Messages[0])
	require.NoError(t, err)
	tool, err := apiconv.FromMessage(got.Messages[1])
	require.NoError(t, err)
	require.Equal(t, input, assistant.ToolCalls()[0].Input)
	require.Equal(t, "aGVsbG8=", tool.ToolResults()[0].Data)
	require.Equal(t, metadata, tool.ToolResults()[0].Metadata)
}

func TestAWindowNamesTheOpenerOfEachRunItDoesNotHold(t *testing.T) {
	h := startChief(t)
	leadID := resumedLead(t, h, "msg-2$$call-2", "msg-3$$call-3")
	brief := appendMessage(t, h, leadID, message.User, message.TextContent{Text: strings.Repeat("é", 301)})
	chatTurn(t, h, leadID, "c1", "one")
	second := appendInjection(t, h, leadID, message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-2$$call-2", Text: "check the pool",
	})
	chatTurn(t, h, leadID, "c2", "two")
	third := appendInjection(t, h, leadID, message.InjectionContent{
		Source: message.InjectionSourceHuman, Kind: message.InjectionKindResume, CallID: "msg-3$$call-3", Text: "ship it", ByUser: true,
	})
	chatTurn(t, h, leadID, "c3", "three")
	chatTurn(t, h, leadID, "c4", "four")
	for id, createdAt := range map[string]int64{brief.ID: 1000, second.ID: 2000, third.ID: 3000} {
		_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE messages SET created_at = ? WHERE id = ?", createdAt, id)
		require.NoError(t, err)
	}

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 4})

	require.NotContains(t, wireIDs(got.Messages), brief.ID)
	require.NotContains(t, wireIDs(got.Messages), second.ID)
	require.NotContains(t, wireIDs(got.Messages), third.ID)
	require.Len(t, got.Runs, 3)
	type opener struct {
		ID, Text, Source string
		ByUser           bool
		OpenedAt         int64
	}
	var openers []opener
	for _, run := range got.Runs {
		openers = append(openers, opener{run.OpenerID, run.OpenerText, run.Source, run.ByUser, run.OpenedAt})
	}
	require.Equal(t, []opener{
		{ID: brief.ID, Text: strings.Repeat("é", 300), OpenedAt: 1000},
		{ID: second.ID, Text: "check the pool", Source: "orchestrator", OpenedAt: 2000},
		{ID: third.ID, Text: "ship it", Source: "human", ByUser: true, OpenedAt: 3000},
	}, openers)
}

func TestAWindowNamesNoOpenerForARunWithoutOne(t *testing.T) {
	h := startChief(t)
	leadID := resumedLead(t, h, "msg-2$$call-2")
	appendMessage(t, h, leadID, message.Assistant, message.TextContent{Text: "picking up"})
	appendMessage(t, h, leadID, message.User, message.TextContent{Text: "a later prompt"})
	appendInjection(t, h, leadID, message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindSteer, CallID: "msg-2$$call-2", Text: "a steer",
	})

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 4})

	require.Len(t, got.Runs, 2)
	for _, run := range got.Runs {
		require.Empty(t, run.OpenerID)
		require.Empty(t, run.OpenerText)
		require.Zero(t, run.OpenedAt)
	}
}

func TestAWindowOfALeadWithNoMessagesNamesItsRunsWithoutOpeners(t *testing.T) {
	h := startChief(t)
	leadID := resumedLead(t, h, "msg-2$$call-2")

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 4})

	require.Empty(t, got.Messages)
	require.Len(t, got.Runs, 2)
	require.Empty(t, got.Runs[0].OpenerID)
}

func TestPagingBeforeAMessageWithoutALimitIsABadRequest(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	sess := createSession(t, c)
	msgs := chatTurn(t, h, sess.ID, "c1", "one")

	_, err := c.Call(t.Context(), "message.branch_path", map[string]any{"session_id": sess.ID, "before": msgs[1].ID}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}

func TestAWindowOfAnUnknownSessionIsNotFound(t *testing.T) {
	h := start(t, false)

	_, err := h.client("gui").Call(t.Context(), "message.branch_path", map[string]any{"session_id": "tally-missing", "limit": 4}, nil)

	requireReason(t, err, api.ReasonNotFound)
}

func TestAWindowOfARunNotInTheSessionIsABadRequest(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	sess := createSession(t, c)
	chatTurn(t, h, sess.ID, "c1", "one")

	_, err := c.Call(t.Context(), "message.branch_path", map[string]any{"session_id": sess.ID, "limit": 4, "call_id": "call-elsewhere"}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}
