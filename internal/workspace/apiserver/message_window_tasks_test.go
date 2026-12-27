package apiserver_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestAWindowNamesTheSpecialistSessionOfEachTaskCall(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	first := appendMessage(t, h, leadID, message.Assistant,
		message.ToolCall{ID: "t1", Name: agent.TaskToolName, Input: `{"prompt":"find the leak"}`, Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse})
	later := appendMessage(t, h, leadID, message.Assistant,
		message.ToolCall{ID: "b1", Name: "bash", Input: "{}", Finished: true},
		message.ToolCall{ID: "t2", Name: agent.TaskToolName, Input: `{"prompt":"carry on"}`, Finished: true},
		message.ToolCall{ID: "t3", Name: agent.TaskToolName, Input: `{"prompt":"never ran"}`, Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse})
	newID := first.ID + "$$t1"
	resumeID := later.ID + "$$t2"
	specialist, err := h.f.Sessions.CreateTaskSession(h.f.Context, newID, leadID, "Find the leak")
	require.NoError(t, err)
	require.NoError(t, h.f.Sessions.CreateSubagentCall(h.f.Context, session.SubagentCall{
		ID: newID, SessionID: specialist.ID, Kind: session.SubagentCallNew, State: session.SubagentCallCompleted,
	}))
	require.NoError(t, h.f.Sessions.CreateSubagentCall(h.f.Context, session.SubagentCall{
		ID: resumeID, SessionID: specialist.ID, Kind: session.SubagentCallResume, Background: true, State: session.SubagentCallRunning,
	}))

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

	require.Equal(t, []api.LeadTask{
		{ToolCallID: "t1", CallID: newID, SessionID: specialist.ID, State: "completed"},
		{ToolCallID: "t2", CallID: resumeID, SessionID: specialist.ID, State: "running"},
	}, got.Tasks)
}

func TestAWindowNamesOnlyTaskCallsAsTasks(t *testing.T) {
	h := startChief(t)
	chiefID, leadID := chiefWithLead(t, h)
	msg := appendMessage(t, h, chiefID, message.Assistant,
		message.ToolCall{ID: "q1", Name: agent.QuestionAnswerToolName, Input: `{"id":"q1","text":"yes"}`, Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse})
	require.NoError(t, h.f.Sessions.CreateSubagentCall(h.f.Context, session.SubagentCall{
		ID: msg.ID + "$$q1", SessionID: leadID, Kind: session.SubagentCallResume, State: session.SubagentCallCompleted,
	}))

	got := branchWindow(t, h, map[string]any{"session_id": chiefID, "limit": 10})

	require.Empty(t, got.Tasks)
}
