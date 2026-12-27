package apiserver_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func appendAsk(t *testing.T, h *harness, leadID, callID, question string, questionID int64) {
	t.Helper()
	input, err := json.Marshal(map[string]string{"question": question})
	require.NoError(t, err)
	appendMessage(t, h, leadID, message.Assistant,
		message.ToolCall{ID: callID, Name: agent.AskChiefToolName, Input: string(input), Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse})
	var metadata string
	if questionID > 0 {
		raw, err := json.Marshal(agent.AskChiefResponseMetadata{QuestionID: questionID})
		require.NoError(t, err)
		metadata = string(raw)
	}
	appendMessage(t, h, leadID, message.Tool, message.ToolResult{
		ToolCallID: callID, Name: agent.AskChiefToolName, Content: fmt.Sprintf("Asked the chief: question q%d.", questionID), Metadata: metadata,
	})
}

func askQuestion(t *testing.T, h *harness, leadID, body string) int64 {
	t.Helper()
	q, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, body, time.Now())
	require.NoError(t, err)
	return q.ID
}

func settleQuestion(t *testing.T, h *harness, id int64, state, answer string) {
	t.Helper()
	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE lead_questions SET state = ?, answer = ? WHERE id = ?", state, answer, id)
	require.NoError(t, err)
}

func TestAWindowSettlesAnAskByTheQuestionItsResultNames(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	askQuestion(t, h, leadID, "Which pool?")
	id := askQuestion(t, h, leadID, "Which pool?")
	settleQuestion(t, h, id, "answered", "the main one")
	appendAsk(t, h, leadID, "a1", "Which pool?", id)
	appendInjection(t, h, leadID, message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, QuestionID: id, ByUser: true,
	})

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

	require.Equal(t, []api.LeadAsk{{ToolCallID: "a1", QuestionID: id, State: "answered", Answer: "the main one", ByUser: true}}, got.Asks)
}

func TestAWindowMatchesAnAskWithoutAQuestionIDOnlyByABodyNoOtherQuestionHas(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	first := askQuestion(t, h, leadID, "Ship it?")
	second := askQuestion(t, h, leadID, "Ship it?")
	unique := askQuestion(t, h, leadID, "Which pool?")
	askQuestion(t, h, leadID, "Ship it?")
	settleQuestion(t, h, first, "answered", "yes")
	settleQuestion(t, h, unique, "answered", "the main one")
	appendAsk(t, h, leadID, "a1", "Ship it?", second)
	appendAsk(t, h, leadID, "a2", "Ship it?", 0)
	appendAsk(t, h, leadID, "a3", "Which pool?", 0)
	appendAsk(t, h, leadID, "a4", "Ship it?", 0)

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

	require.Equal(t, []api.LeadAsk{
		{ToolCallID: "a1", QuestionID: second, State: "open"},
		{ToolCallID: "a3", QuestionID: unique, State: "answered", Answer: "the main one"},
	}, got.Asks)
}

func TestAWindowMatchesAUniqueBodyOnce(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	id := askQuestion(t, h, leadID, "Which pool?")
	appendAsk(t, h, leadID, "a1", "Which pool?", id)
	appendAsk(t, h, leadID, "a2", "Which pool?", 0)

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

	require.Equal(t, []api.LeadAsk{{ToolCallID: "a1", QuestionID: id, State: "open"}}, got.Asks)
}

func TestAWindowSettlesADismissedAsk(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	id := askQuestion(t, h, leadID, "Ship it?")
	settleQuestion(t, h, id, "dismissed", "already shipped")
	appendAsk(t, h, leadID, "a1", "Ship it?", id)
	appendInjection(t, h, leadID, message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, QuestionID: id,
	})

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

	require.Equal(t, []api.LeadAsk{{ToolCallID: "a1", QuestionID: id, State: "dismissed", Answer: "already shipped"}}, got.Asks)
}

func TestAWindowShowsAnOpenAskAsOpen(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	id := askQuestion(t, h, leadID, "Ship it?")
	appendMessage(t, h, leadID, message.Assistant,
		message.ToolCall{ID: "b1", Name: "bash", Input: "{}", Finished: true},
		message.ToolCall{ID: "a1", Name: agent.AskChiefToolName, Input: `{"question":"Ship it?"}`, Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse})
	appendMessage(t, h, leadID, message.Tool,
		message.ToolResult{ToolCallID: "b1", Name: "bash", Content: "ok"},
		message.ToolResult{ToolCallID: "a1", Name: agent.AskChiefToolName, Content: "Asked the chief.", Metadata: fmt.Sprintf(`{"question_id":%d}`, id)})

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

	require.Equal(t, []api.LeadAsk{{ToolCallID: "a1", QuestionID: id, State: "open"}}, got.Asks)
}

func TestAWindowLeavesOutOnlyTheAsksWithNoQuestion(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	id := askQuestion(t, h, leadID, "Ship it?")
	appendAsk(t, h, leadID, "a1", "Which pool?", 0)
	appendAsk(t, h, leadID, "a2", "Ship it?", 999)
	appendAsk(t, h, leadID, "a3", "Ship it?", 0)

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

	require.Equal(t, []api.LeadAsk{{ToolCallID: "a3", QuestionID: id, State: "open"}}, got.Asks)
}

func TestAWindowTakesAnOlderAnswerInTheUsersWordsAsTheUsers(t *testing.T) {
	tests := map[string]struct {
		text string
		want bool
	}{
		"the user's":         {text: "The user answered your question q%d:\n\nthe main one", want: true},
		"the chief's":        {text: "The chief answered your question q%d:\n\nthe main one"},
		"quoting the user's": {text: "Note: The user answered your question q%d:\n\nthe main one"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := startChief(t)
			_, leadID := chiefWithLead(t, h)
			id := askQuestion(t, h, leadID, "Which pool?")
			settleQuestion(t, h, id, "answered", "the main one")
			appendAsk(t, h, leadID, "a1", "Which pool?", id)
			appendInjection(t, h, leadID, message.InjectionContent{
				Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, QuestionID: id, Text: fmt.Sprintf(tc.text, id),
			})

			got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

			require.Len(t, got.Asks, 1)
			require.Equal(t, tc.want, got.Asks[0].ByUser)
		})
	}
}

func TestARunOpenedByAnOlderAnswerInTheUsersWordsIsTheUsers(t *testing.T) {
	tests := map[string]struct {
		questionID int64
		text       string
		want       bool
	}{
		"the user's answer":       {questionID: 4, text: "The user answered your question q4:\n\nyes", want: true},
		"the chief's answer":      {questionID: 4, text: "The chief answered your question q4:\n\nyes"},
		"the words without an ID": {text: "The user answered your question q4:\n\nyes"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := startChief(t)
			leadID := resumedLead(t, h, "msg-2$$call-2")
			chatTurn(t, h, leadID, "c1", "one")
			appendInjection(t, h, leadID, message.InjectionContent{
				Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-2$$call-2",
				QuestionID: tc.questionID, Text: tc.text,
			})

			got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

			require.Len(t, got.Runs, 2)
			require.Equal(t, tc.want, got.Runs[1].ByUser)
		})
	}
}
