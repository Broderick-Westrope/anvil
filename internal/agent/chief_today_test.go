package agent

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

func TestTheChiefsPromptCarriesNoEmptyTodoReminder(t *testing.T) {
	t.Parallel()
	chief := &sessionAgent{chiefSummary: true}
	orchestrator := &sessionAgent{}

	require.Empty(t, chief.preparePrompt(nil, false), "the chief's history starts with no reminder")
	require.Contains(t, textOf(orchestrator.preparePrompt(nil, false)[0]), "todo list is currently empty")
}

func TestTheChiefsTodosAreHisToday(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	input := map[string]any{"todos": []map[string]string{{"content": "Land ferry-sync", "status": "in_progress", "active_form": "Merge PR #12"}}}

	chief := runTool(t, f.c.todosTool(config.AgentOrchestrator, chiefDepth), f.chief.ID, input)
	lead := runTool(t, f.c.todosTool(config.AgentLead, chiefDepth-1), f.leadID, input)

	require.Contains(t, chief.Content, "Status: 0 pending, 1 in progress, 0 completed\nThe user's Today list is updated.")
	require.NotContains(t, chief.Content, "continue to use the todo list")
	require.Contains(t, lead.Content, "continue to use the todo list")
}
