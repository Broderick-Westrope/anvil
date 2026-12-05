package branchfixture_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func TestWithAgentsDefinesAgentsThatRun(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithAgents("reviewer", "planner"))
	parent, err := f.Workspace.CreateSession(f.Context, "parent")
	require.NoError(t, err)
	require.NoError(t, f.Sessions.Rename(f.Context, parent.ID, "parent", true))
	for _, name := range []string{"reviewer", "planner"} {
		f.Provider.Enqueue(
			branchfixture.Response{ToolName: "task", ToolInput: `{"subagent_type":"` + name + `","prompt":"go","description":"go"}`},
			branchfixture.Response{Text: "done by " + name},
			branchfixture.Response{Text: "done"},
		)
		_, err := f.Coordinator.Run(f.Context, parent.ID, "delegate to "+name)
		require.NoError(t, err)
	}
	requests := f.Provider.Requests()
	require.Contains(t, requests[1].Body, "You are reviewer.")
	require.Contains(t, requests[4].Body, "You are planner.")
	require.Contains(t, requests[2].Body, "done by reviewer")
}

func TestNewWithoutAgentsLoadsNoPlugins(t *testing.T) {
	f := branchfixture.New(t)
	require.Empty(t, f.Config.Config().Plugins)
}
