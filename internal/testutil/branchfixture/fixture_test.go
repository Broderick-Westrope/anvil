package branchfixture_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

const taskTool = `"name":"task"`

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
	require.NotContains(t, requests[1].Body, taskTool, "an agent that delegates to no one has no task tool")
	require.Contains(t, requests[4].Body, "You are planner.")
	require.Contains(t, requests[2].Body, "done by reviewer")
}

func TestWithAgentDelegatingGivesTheAgentTheTaskTool(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithAgentDelegating("coder", "helper"), branchfixture.WithAgents("helper"))
	parent, err := f.Workspace.CreateSession(f.Context, "parent")
	require.NoError(t, err)
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "task", ToolInput: `{"subagent_type":"coder","prompt":"go","description":"go"}`},
		branchfixture.Response{Text: "done by coder"},
		branchfixture.Response{Text: "done"},
	)

	_, err = f.Coordinator.Run(f.Context, parent.ID, "delegate to coder")

	require.NoError(t, err)
	requests := f.Provider.Requests()
	require.Contains(t, requests[1].Body, "You are coder.")
	require.Contains(t, requests[1].Body, taskTool)
}

func TestAResponseCanCallSeveralTools(t *testing.T) {
	f := branchfixture.New(t)
	parent, err := f.Workspace.CreateSession(f.Context, "parent")
	require.NoError(t, err)
	f.Provider.Enqueue(
		branchfixture.Response{Tools: []branchfixture.ToolUse{
			{Name: "view", Input: `{"file_path":"one.txt"}`},
			{Name: "view", Input: `{"file_path":"two.txt"}`},
		}},
		branchfixture.Response{Text: "done"},
	)

	_, err = f.Coordinator.Run(f.Context, parent.ID, "look")

	require.NoError(t, err)
	body := f.Provider.Requests()[1].Body
	require.Contains(t, body, `"tool_use_id":"tool_local"`)
	require.Contains(t, body, `"tool_use_id":"tool_local_2"`)
	require.Contains(t, body, "one.txt")
	require.Contains(t, body, "two.txt")
}

func TestWithPreToolUseHookRunsTheHookBeforeATool(t *testing.T) {
	hookLog := filepath.Join(t.TempDir(), "hook.log")
	f := branchfixture.New(t, branchfixture.WithPreToolUseHook(config.HookConfig{Matcher: "^view$", Command: "echo ran >> " + hookLog}))
	parent, err := f.Workspace.CreateSession(f.Context, "parent")
	require.NoError(t, err)
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "view", ToolInput: `{"file_path":"missing.txt"}`},
		branchfixture.Response{Text: "done"},
	)

	_, err = f.Coordinator.Run(f.Context, parent.ID, "look")

	require.NoError(t, err)
	ran, err := os.ReadFile(hookLog)
	require.NoError(t, err)
	require.Equal(t, "ran\n", string(ran))
}

func TestNewWithoutAgentsLoadsNoPlugins(t *testing.T) {
	f := branchfixture.New(t)
	require.Empty(t, f.Config.Config().Plugins)
	require.Empty(t, f.Config.Config().Hooks)
}
