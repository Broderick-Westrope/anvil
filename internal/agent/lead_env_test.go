package agent

import (
	"context"
	"testing"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

func TestALeadRunsInAnIsolatedEnvironment(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	roots := make(chan string, 1)
	lead := newMockAgent(reloadTestProvider, 1000, func(ctx context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
		roots <- shell.IsolatedEnvRoot(ctx)
		return agentResultWithText("done"), nil
	})
	lead.model.ModelCfg.Model = reloadTestModel
	f.c.agents.Set(config.AgentLead+"|3", lead)

	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	resp := runTaskTool(t, task, f.chief.ID, TaskParams{Prompt: "keep going", Resume: f.handle, Description: "Fix the leak"})
	require.False(t, resp.IsError, resp.Content)

	require.Equal(t, f.leadID, <-roots)
}

func TestASpecialistOutsideALeadIsntIsolated(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t))
	roots := make(chan string, 1)
	fixer := newMockAgent(reloadTestProvider, 1000, func(ctx context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
		roots <- shell.IsolatedEnvRoot(ctx)
		return agentResultWithText("done"), nil
	})
	fixer.model.ModelCfg.Model = reloadTestModel
	c.agents.Set("helper|2", fixer)
	parent, err := c.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)

	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, orchestratorDepth)
	require.NoError(t, err)
	resp := runTaskTool(t, task, parent.ID, TaskParams{Prompt: "fix it", SubagentType: "helper", Description: "Fix it"})
	require.False(t, resp.IsError, resp.Content)

	require.Empty(t, <-roots)
}
