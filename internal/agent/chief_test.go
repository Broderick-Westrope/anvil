package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

const testChiefSessionID = "chief-session"

// asChief makes the coordinator's process hold the chief lease.
func asChief(cfg *config.ConfigStore) {
	cfg.Overrides().ChiefSessionID = testChiefSessionID
}

func TestTopLevelDepthDependsOnChiefMode(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		setup []func(*config.ConfigStore)
		want  int
	}{
		"ordinary process": {want: 3},
		"chief process":    {setup: []func(*config.ConfigStore){asChief}, want: 4},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, _ := newReloadTestCoordinator(t, testEnv(t), tt.setup...)
			require.Equal(t, tt.want, c.getOrchestrator().(*sessionAgent).depth)
		})
	}
}

// taskToolOf returns the task tool agent was built with.
func taskToolOf(t *testing.T, agent SessionAgent) fantasy.AgentTool {
	t.Helper()
	all := agent.(*sessionAgent).tools.Copy()
	i := slices.IndexFunc(all, func(tool fantasy.AgentTool) bool { return tool.Info().Name == TaskToolName })
	require.NotEqual(t, -1, i, "no task tool")
	return all[i]
}

// taskCallSeq numbers runTaskTool's calls so each has its own ID.
var taskCallSeq atomic.Int64

func runTaskTool(t *testing.T, task fantasy.AgentTool, parentID string, params TaskParams) fantasy.ToolResponse {
	t.Helper()
	ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, parentID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, "msg-1")
	input, err := json.Marshal(struct {
		TaskParams
		Label string `json:"label"`
	}{params, params.Description})
	require.NoError(t, err)
	callID := fmt.Sprintf("call-%s-%d", t.Name(), taskCallSeq.Add(1))
	resp, err := task.Run(ctx, fantasy.ToolCall{ID: callID, Name: TaskToolName, Input: string(input)})
	require.NoError(t, err)
	return resp
}

func TestRebuildsKeepTheChiefsDepth(t *testing.T) {
	t.Parallel()
	tests := map[string]func(c *coordinator) error{
		"update models": func(c *coordinator) error { return c.UpdateModels(t.Context()) },
		"refresh mcp":   func(c *coordinator) error { return c.RefreshMCPTools(t.Context(), "x") },
		"reload plugins": func(c *coordinator) error {
			_, err := c.ReloadPlugins(t.Context())
			return err
		},
	}
	for name, rebuild := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			c, _ := newReloadTestCoordinator(t, env, asChief)
			parent, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
			require.NoError(t, err)
			require.NoError(t, rebuild(c))
			for _, depth := range []string{"2", "3"} {
				c.agents.Set(config.AgentLead+"|"+depth, newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
					return agentResultWithText("ran at depth " + depth), nil
				}))
			}

			chief := c.getOrchestrator()
			resp := runTaskTool(t, taskToolOf(t, chief), parent.ID, TaskParams{Prompt: "p", SubagentType: config.AgentLead, Description: "d"})

			require.True(t, strings.HasSuffix(withoutSubagentID(resp.Content), "ran at depth 3"), resp.Content)
			require.True(t, hasQuickShell(chief.(*sessionAgent).tools.Copy()), "the chief keeps its quick shell")
		})
	}
}

func TestOnlyTopLevelAgentsAreWoken(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief bool
		agent string
		depth int
		want  bool
	}{
		"orchestrator":            {agent: config.AgentOrchestrator, depth: 3, want: true},
		"specialist":              {agent: "helper", depth: 2},
		"chief":                   {chief: true, agent: config.AgentOrchestrator, depth: 4, want: true},
		"lead":                    {chief: true, agent: config.AgentLead, depth: 3},
		"specialist under a lead": {chief: true, agent: "helper", depth: 2},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var setup []func(*config.ConfigStore)
			if tt.chief {
				setup = append(setup, asChief)
			}
			c, _ := newReloadTestCoordinator(t, testEnv(t), setup...)
			c.onIdle = func(string) {}
			c.jobWakeEnabled = func() bool { return true }

			built, err := c.buildAgent(t.Context(), tt.agent, c.agentConfigs["helper"], tt.depth, false)
			require.NoError(t, err)

			sa := built.(*sessionAgent)
			require.Equal(t, tt.want, sa.onIdle != nil, "onIdle")
			require.Equal(t, tt.want, sa.shellWakes != nil, "shellWakes")
			require.Equal(t, tt.want, sa.backgroundTasks != nil, "backgroundTasks")
		})
	}
}

func TestUserFacingRolesGetTopLevelExtras(t *testing.T) {
	t.Parallel()
	topOnly := config.HookConfig{Command: "true"}
	tests := map[string]struct {
		chief bool
		agent string
		depth int
		want  bool
	}{
		"orchestrator":            {agent: config.AgentOrchestrator, depth: 3, want: true},
		"specialist":              {agent: "explorer", depth: 2},
		"chief":                   {chief: true, agent: config.AgentOrchestrator, depth: 4, want: true},
		"lead":                    {chief: true, agent: config.AgentLead, depth: 3, want: true},
		"specialist under a lead": {chief: true, agent: "explorer", depth: 2},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			if tt.chief {
				asChief(cfg)
			}
			cfg.Config().MCP = nil
			cfg.Config().Hooks = map[string][]config.HookConfig{hooks.EventPreToolUse: {topOnly}}
			c := &coordinator{cfg: cfg}
			agentCfg := config.Agent{ID: tt.agent, AllowedTools: []string{tools.ViewToolName}}

			builtTools, _, err := c.buildToolsWithState(t.Context(), agentCfg, tt.depth, nil, nil, nil, nil, nil)
			require.NoError(t, err)

			i := slices.IndexFunc(builtTools, func(tool fantasy.AgentTool) bool { return tool.Info().Name == tools.ViewToolName })
			require.GreaterOrEqual(t, i, 0)
			_, wrapped := builtTools[i].(*hookedTool)
			require.Equal(t, tt.want, wrapped, "hooks")
		})
	}
}

// builtPrompt returns agentName's system prompt at depth.
func builtPrompt(t *testing.T, c *coordinator, agentName string, depth int) string {
	t.Helper()
	p, err := c.buildPrompt(agentName, c.agentConfigs[agentName], depth)
	require.NoError(t, err)
	built, err := p.Build(t.Context(), reloadTestProvider, reloadTestModel, c.cfg)
	require.NoError(t, err)
	return built
}

func TestTheLeadRoleExistsOnlyInChiefMode(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		setup []func(*config.ConfigStore)
		want  bool
	}{
		"ordinary process": {},
		"chief process":    {setup: []func(*config.ConfigStore){asChief}, want: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, _ := newReloadTestCoordinator(t, testEnv(t), tt.setup...)
			_, ok := c.agentConfigs[config.AgentLead]
			require.Equal(t, tt.want, ok, "at startup")

			_, err := c.ReloadPlugins(t.Context())
			require.NoError(t, err)
			lead, ok := c.agentConfigs[config.AgentLead]
			require.Equal(t, tt.want, ok, "after a plugin reload")
			if tt.want {
				orch := c.agentConfigs[config.AgentOrchestrator]
				require.Equal(t, orch.AllowedTools, lead.AllowedTools)
				require.Equal(t, orch.AllowedMCP, lead.AllowedMCP)
			}
		})
	}
}

func TestTheLeadPromptIsTheOrchestratorsWithALeadSection(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), asChief)
	orchestratorIntro := "You are Anvil, a powerful AI coding orchestrator"

	lead := builtPrompt(t, c, config.AgentLead, 3)
	chief := builtPrompt(t, c, config.AgentOrchestrator, 4)

	require.Contains(t, lead, orchestratorIntro)
	require.Contains(t, lead, "@helper")
	require.Contains(t, lead, "<lead>")
	require.Contains(t, lead, "Recorded:")
	require.NotContains(t, lead, "@lead")
	require.NotContains(t, chief, "@lead")
	require.NotContains(t, chief, "<lead>")
}

func TestALeadDelegatesToEverySpecialist(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env, asChief)
	parent, err := env.sessions.Create(t.Context(), "Lead", t.TempDir())
	require.NoError(t, err)
	lead, err := c.getOrBuildAgent(t.Context(), config.AgentLead, 3, "")
	require.NoError(t, err)
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("helper done"), nil
	}))
	task := taskToolOf(t, lead)

	_, background := task.Info().Parameters["run_in_background"]
	require.False(t, background, "a lead's task calls run in the foreground")
	tests := map[string]struct {
		target string
		want   string
	}{
		"a specialist": {target: "helper", want: "helper done"},
		"a lead":       {target: config.AgentLead, want: errOnlyChiefStartsLeads},
		"unknown":      {target: "nope", want: `unknown subagent_type "nope"; valid types: helper`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := runTaskTool(t, task, parent.ID, TaskParams{Prompt: "p", SubagentType: tt.target, Description: "d"})
			require.Equal(t, tt.want, withoutSubagentID(resp.Content))
		})
	}
}

// withOtherModel adds a second model to the test provider.
func withOtherModel(cfg *config.ConfigStore) {
	providerCfg, _ := cfg.Config().Providers.Get(reloadTestProvider)
	providerCfg.Models = append(slices.Clone(providerCfg.Models), catwalk.Model{ID: "other", ContextWindow: 10000, DefaultMaxTokens: 1000})
	cfg.Config().Providers.Set(reloadTestProvider, providerCfg)
}

func TestALeadStartsOnTheChiefsModel(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), asChief, withOtherModel)
	other := config.SelectedModel{Provider: reloadTestProvider, Model: "other", ReasoningEffort: "high"}
	small := c.cfg.Config().Models[config.SelectedModelTypeSmall]
	ctx := context.WithValue(t.Context(), modelSelectionKey{}, modelSelection{large: other, small: small})

	lead, err := c.getOrBuildAgent(ctx, config.AgentLead, 3, "")
	require.NoError(t, err)
	helper, err := c.getOrBuildAgent(ctx, "helper", 2, "")
	require.NoError(t, err)

	require.Equal(t, other, lead.Model().ModelCfg)
	require.Equal(t, reloadTestModel, helper.Model().ModelCfg.Model)
}

func TestAResumedLeadRunsOnItsStoredModelNotTheChiefs(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), asChief, withOtherModel)
	chiefs := config.SelectedModel{Provider: reloadTestProvider, Model: reloadTestModel, ReasoningEffort: "high"}
	small := c.cfg.Config().Models[config.SelectedModelTypeSmall]
	ctx := context.WithValue(t.Context(), modelSelectionKey{}, modelSelection{large: chiefs, small: small})

	lead, err := c.getOrBuildAgent(ctx, config.AgentLead, 3, reloadTestProvider+"/other")
	require.NoError(t, err)

	require.Equal(t, "other", lead.Model().ModelCfg.Model)
}

func TestALeadResumeKeepsItsStoredModel(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), asChief, withOtherModel)

	override, refusal := c.storedModelOverride(session.Subagent{Handle: "x", AgentType: config.AgentLead, Provider: reloadTestProvider, Model: "other"})

	require.Empty(t, refusal)
	require.Equal(t, reloadTestProvider+"/other", override)
}

// toolNames lists the names of agent's tools.
func toolNames(agent SessionAgent) []string {
	var names []string
	for _, tool := range agent.(*sessionAgent).tools.Copy() {
		names = append(names, tool.Info().Name)
	}
	return names
}

func hasQuickShell(built []fantasy.AgentTool) bool {
	i := slices.IndexFunc(built, func(tool fantasy.AgentTool) bool { return tool.Info().Name == tools.BashToolName })
	if i < 0 {
		return false
	}
	_, background := built[i].Info().Parameters["run_in_background"]
	return !background
}

func TestTheChiefCantDoTheWorkItself(t *testing.T) {
	t.Parallel()
	removed := []string{tools.EditToolName, tools.MultiEditToolName, tools.WriteToolName, tools.DownloadToolName, tools.RenameToolName}
	kept := []string{TaskToolName, tools.BashToolName, tools.ViewToolName, tools.GrepToolName, tools.TodosToolName, tools.JobOutputToolName, tools.JobKillToolName, tools.JobListToolName}
	tests := map[string]struct {
		chief     bool
		agent     string
		depth     int
		wantChief bool
	}{
		"orchestrator":            {agent: config.AgentOrchestrator, depth: 3},
		"chief":                   {chief: true, agent: config.AgentOrchestrator, depth: 4, wantChief: true},
		"lead":                    {chief: true, agent: config.AgentLead, depth: 3},
		"orchestrator in a chief": {chief: true, agent: config.AgentOrchestrator, depth: 2},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			if tt.chief {
				asChief(cfg)
			}
			cfg.Config().MCP = nil
			c := &coordinator{cfg: cfg}

			built, _, err := c.buildToolsWithState(t.Context(), config.Agent{ID: tt.agent}, tt.depth, nil, nil, nil, nil, nil)
			require.NoError(t, err)

			var names []string
			for _, tool := range built {
				names = append(names, tool.Info().Name)
			}
			for _, name := range removed {
				require.Equal(t, !tt.wantChief, slices.Contains(names, name), name)
			}
			for _, name := range kept {
				require.Contains(t, names, name)
			}
			require.Equal(t, tt.wantChief, hasQuickShell(built), "the chief's bash is the quick shell")
			require.Equal(t, tt.wantChief, slices.Contains(names, tools.NoteEditToolName), "only the chief records with note_edit")
		})
	}
}

func TestTheChiefHasNoTerminal(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief bool
		agent string
		depth int
		want  bool
	}{
		"orchestrator": {agent: config.AgentOrchestrator, depth: 3, want: true},
		"chief":        {chief: true, agent: config.AgentOrchestrator, depth: 4},
		"lead":         {chief: true, agent: config.AgentLead, depth: 3, want: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			if tt.chief {
				asChief(cfg)
			}
			c := &coordinator{cfg: cfg}

			access, err := c.toolAccess(config.Agent{ID: tt.agent}, tt.depth)
			require.NoError(t, err)

			require.Equal(t, tt.want, access.allowsMCPServer(terminalMCPServer))
			require.Equal(t, tt.want, access.allowsMCPTool(terminalMCPServer, "spawn"))
			require.True(t, access.allowsMCPServer("linear"))
			require.True(t, access.allowsMCPTool("linear", "list_issues"))
		})
	}
}

func TestOnlyTheChiefGetsTheChiefSection(t *testing.T) {
	t.Parallel()
	ordinary, _ := newReloadTestCoordinator(t, testEnv(t))
	chiefCoord, _ := newReloadTestCoordinator(t, testEnv(t), asChief)

	require.NotContains(t, builtPrompt(t, ordinary, config.AgentOrchestrator, 3), "<chief_of_staff>")
	require.Contains(t, builtPrompt(t, chiefCoord, config.AgentOrchestrator, 4), "<chief_of_staff>")
	require.NotContains(t, builtPrompt(t, chiefCoord, config.AgentLead, 3), "<chief_of_staff>")

	_, err := chiefCoord.ReloadPlugins(t.Context())
	require.NoError(t, err)
	chief := chiefCoord.getOrchestrator().(*sessionAgent)
	require.Contains(t, chief.systemPrompt.Get(), "<chief_of_staff>", "after a plugin reload")
}

// newChiefBackgroundCoordinator returns a chief coordinator whose task
// calls can run in the background, with a lead that replies at once, and
// the chief's session.
func newChiefBackgroundCoordinator(t *testing.T) (*coordinator, session.Session, *jobevents.Store) {
	t.Helper()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env, asChief)
	store, _ := newJobEventsStore()
	c.jobEvents = store
	c.lifetime = t.Context()
	c.endRowDelay = time.Millisecond
	WithBackgroundTasks(testInstanceID, func() bool { return true })(c)
	lead := newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("lead done"), nil
	})
	lead.model.ModelCfg.Model = reloadTestModel
	c.agents.Set(config.AgentLead+"|3", lead)
	chief, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	return c, chief, store
}

func TestTheChiefsTaskStartsOnlyLeads(t *testing.T) {
	t.Parallel()
	c, chief, store := newChiefBackgroundCoordinator(t)
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)

	resp := runTaskTool(t, task, chief.ID, TaskParams{Prompt: "p", SubagentType: "helper", Description: "d"})

	require.False(t, resp.IsError, resp.Content)
	queuedResult(t, store, chief.ID)
	handle := strings.TrimPrefix(subagentIDFooter.FindString(resp.Content), "\n\nsubagent_id: ")
	sub, err := c.sessions.GetSubagentByHandle(t.Context(), chief.ID, handle)
	require.NoError(t, err)
	require.Equal(t, config.AgentLead, sub.AgentType, "the chief's task has no subagent_type")
}

func TestLeadsAlwaysRunInTheBackground(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		background bool
	}{
		"asked for the foreground": {},
		"asked for the background": {background: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, chief, store := newChiefBackgroundCoordinator(t)
			task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
			require.NoError(t, err)

			started := runTaskTool(t, task, chief.ID, TaskParams{Prompt: "p", SubagentType: config.AgentLead, Description: "Fix the leak", RunInBackground: tt.background})
			require.False(t, started.IsError, started.Content)
			require.Contains(t, started.Content, "in the background")
			queuedResult(t, store, chief.ID)
			require.Eventually(t, func() bool { return c.background.count() == 0 }, 5*time.Second, time.Millisecond)

			handle := strings.TrimPrefix(subagentIDFooter.FindString(started.Content), "\n\nsubagent_id: ")
			resumed := runTaskTool(t, task, chief.ID, TaskParams{Prompt: "again", Resume: handle, Description: "Fix the leak", RunInBackground: tt.background})
			require.False(t, resumed.IsError, resumed.Content)
			require.Contains(t, resumed.Content, "in the background")
			queuedResult(t, store, chief.ID)
		})
	}
}

func TestLeadHandleIsTheDescriptionsPhrase(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		description string
		want        string
	}{
		"words":                   {description: "HERDR env leak", want: "herdr-env-leak"},
		"punctuation":             {description: "  Add hello.txt: greeting!", want: "add-hello-txt-greeting"},
		"more than four words":    {description: "fix the flaky e2e login test", want: "fix-the-flaky-e2e"},
		"over 40 characters":      {description: "internationalisation localisation configuration", want: "internationalisation-localisation"},
		"a short word past 40":    {description: "internationalisation localisation configuration fix", want: "internationalisation-localisation"},
		"edge letters and digits": {description: "Fix z90 bug", want: "fix-z90-bug"},
		"one long word":           {description: strings.Repeat("a", 50), want: strings.Repeat("a", 40)},
		"exactly 40 characters":   {description: strings.Repeat("a", 19) + " " + strings.Repeat("b", 20), want: strings.Repeat("a", 19) + "-" + strings.Repeat("b", 20)},
		"nothing usable":          {description: "--- !!", want: ""},
		"letters outside a to z":  {description: "café déjà", want: "caf-d-j"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, leadHandle(tt.description))
		})
	}
}

func TestStartingALeadNamesItAndRecordsIt(t *testing.T) {
	t.Parallel()
	c, chief, store := newChiefBackgroundCoordinator(t)
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	leads := c.sessions
	start := func(description string) string {
		t.Helper()
		resp := runTaskTool(t, task, chief.ID, TaskParams{Prompt: "p", SubagentType: config.AgentLead, Description: description})
		require.False(t, resp.IsError, resp.Content)
		queuedResult(t, store, chief.ID)
		handle := strings.TrimPrefix(subagentIDFooter.FindString(resp.Content), "\n\nsubagent_id: ")
		sub, err := c.sessions.GetSubagentByHandle(t.Context(), chief.ID, handle)
		require.NoError(t, err)
		lead, ok, err := leads.GetLead(t.Context(), sub.SessionID)
		require.NoError(t, err)
		require.True(t, ok, "no leads row")
		require.Equal(t, chief.ID, lead.ChiefSessionID)
		return handle
	}

	require.Equal(t, "herdr-env-leak", start("HERDR env leak"))
	require.Regexp(t, `^herdr-env-leak-[0-9a-f]{4}$`, start("HERDR env leak"))
	require.Regexp(t, `^lead-[0-9a-f]{4}$`, start("!!"))
}

func TestSpecialistsGetNoLeadsRow(t *testing.T) {
	t.Parallel()
	c, env, parent := newSubagentCallCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("done"), nil
	})

	resp, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))
	require.NoError(t, err)

	handle := strings.TrimPrefix(subagentIDFooter.FindString(resp.Content), "\n\nsubagent_id: ")
	require.Regexp(t, `^fixer-[0-9a-f]{4}$`, handle)
	sub, err := env.sessions.GetSubagentByHandle(t.Context(), parent.ID, handle)
	require.NoError(t, err)
	_, ok, err := env.sessions.GetLead(t.Context(), sub.SessionID)
	require.NoError(t, err)
	require.False(t, ok)
}

// busyAgent is an orchestrator running a turn in each of busy's sessions.
type busyAgent struct {
	*mockSessionAgent
	busy []string
}

func (b busyAgent) IsSessionBusy(sessionID string) bool { return slices.Contains(b.busy, sessionID) }
func (b busyAgent) IsBusy() bool                        { return len(b.busy) > 0 }

func TestForegroundBusyIgnoresLeadsInAChief(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief        bool
		busySessions []string
		background   bool
		want         bool
	}{
		"idle":                                 {},
		"ordinary turn":                        {busySessions: []string{"s"}, want: true},
		"ordinary background task":             {background: true, want: true},
		"chief turn":                           {chief: true, busySessions: []string{testChiefSessionID}, want: true},
		"chief idle with a lead running":       {chief: true, background: true},
		"chief idle with another session busy": {chief: true, busySessions: []string{"other"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			if tt.chief {
				asChief(cfg)
			}
			c := &coordinator{cfg: cfg}
			c.setOrchestratorForTest(busyAgent{mockSessionAgent: newMockAgent(testProvider, 1000, nil), busy: tt.busySessions})
			if tt.background {
				require.NoError(t, c.background.add(&backgroundCall{BackgroundTask: BackgroundTask{CallID: "call"}, done: make(chan struct{})}))
			}

			require.Equal(t, tt.want, c.IsForegroundBusy())
		})
	}
}

func TestOnlyTheChiefProcessWritesToTheChiefSessionAndRunsNothingElseTopLevel(t *testing.T) {
	t.Parallel()
	entries := map[string]func(c *coordinator, sessionID string) error{
		"run": func(c *coordinator, sessionID string) error {
			_, err := c.Run(t.Context(), sessionID, "hi")
			return err
		},
		"wake": func(c *coordinator, sessionID string) error {
			_, err := c.RunWake(t.Context(), sessionID, func() bool { return true })
			return err
		},
		"summarize": func(c *coordinator, sessionID string) error {
			return c.Summarize(t.Context(), sessionID)
		},
	}
	tests := map[string]struct {
		chiefProcess bool
		target       string
		want         error
	}{
		"ordinary process, chief session":  {target: "chief", want: session.ErrChiefReadOnly},
		"ordinary process, other session":  {target: "other"},
		"chief process, chief session":     {chiefProcess: true, target: "chief"},
		"chief process, other session":     {chiefProcess: true, target: "other", want: ErrOnlyChiefSessionRuns},
		"chief process, a child session":   {chiefProcess: true, target: "child"},
		"ordinary process, a lead session": {target: "lead", want: ErrLeadRunsUnderChief},
		"chief process, a lead session":    {chiefProcess: true, target: "lead", want: ErrLeadRunsUnderChief},
	}
	for entry, call := range entries {
		for name, tt := range tests {
			t.Run(entry+"/"+name, func(t *testing.T) {
				t.Parallel()
				env := testEnv(t)
				chief, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
				require.NoError(t, err)
				other, err := env.sessions.Create(t.Context(), "Other", t.TempDir())
				require.NoError(t, err)
				markChief(t, env, chief.ID)
				c, _ := newReloadTestCoordinator(t, env, func(cfg *config.ConfigStore) {
					if tt.chiefProcess {
						cfg.Overrides().ChiefSessionID = chief.ID
					}
				})
				orch := newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
					return agentResultWithText("ok"), nil
				})
				c.setOrchestratorForTest(orch)
				child := newTestChild(t, env, chief.ID)
				lead, err := env.sessions.CreateTaskSession(t.Context(), "msg$$lead-"+t.Name(), chief.ID, "lead")
				require.NoError(t, err)
				_, err = env.sessions.CreateLeadSubagent(t.Context(), session.Subagent{
					SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: config.AgentLead, Depth: 3,
				}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
				require.NoError(t, err)
				target := map[string]string{"chief": chief.ID, "other": other.ID, "child": child, "lead": lead.ID}[tt.target]

				err = call(c, target)

				if tt.want != nil {
					require.ErrorIs(t, err, tt.want)
				} else {
					require.NoError(t, err)
				}
			})
		}
	}
}

// unreadableMark fails to read the chief mark.
type unreadableMark struct{ session.Service }

func (unreadableMark) ChiefSessionID(context.Context) (string, error) {
	return "", errors.New("database is locked")
}

func TestARunIsRefusedWhenTheChiefMarkCantBeRead(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	other, err := env.sessions.Create(t.Context(), "Other", t.TempDir())
	require.NoError(t, err)
	c, _ := newReloadTestCoordinator(t, env)
	c.sessions = unreadableMark{env.sessions}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("ok"), nil
	}))

	require.ErrorContains(t, c.Summarize(t.Context(), other.ID), "database is locked")
}

func TestOnlyAChildSessionsRunLooksUpLeads(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	other, err := env.sessions.Create(t.Context(), "Other", t.TempDir())
	require.NoError(t, err)
	child := newTestChild(t, env, other.ID)
	c, _ := newReloadTestCoordinator(t, env)
	c.sessions = unreadableLeads{env.sessions}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("ok"), nil
	}))

	require.NoError(t, c.Summarize(t.Context(), other.ID), "a top-level session can't be a lead")
	require.ErrorContains(t, c.Summarize(t.Context(), child), "database is locked")
}

func TestTheChiefMarkIsReadOnEachWrite(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	first, err := env.sessions.Create(t.Context(), "First chief", t.TempDir())
	require.NoError(t, err)
	second, err := env.sessions.Create(t.Context(), "Second chief", t.TempDir())
	require.NoError(t, err)
	markChief(t, env, first.ID)
	c, _ := newReloadTestCoordinator(t, env)
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("ok"), nil
	}))
	require.ErrorIs(t, c.Summarize(t.Context(), first.ID), session.ErrChiefReadOnly)

	markChief(t, env, second.ID)

	require.NoError(t, c.Summarize(t.Context(), first.ID), "the mark moved with --fresh")
	require.ErrorIs(t, c.Summarize(t.Context(), second.ID), session.ErrChiefReadOnly)
}

func TestOnlyTheChiefStartsOrResumesLeads(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	child := newTestChild(t, env, parent.ID)
	_, err = env.sessions.CreateLeadSubagent(t.Context(), session.Subagent{
		SessionID: child, ParentSessionID: parent.ID, Handle: "old-lead", Origin: session.SubagentOriginTask,
		AgentType: config.AgentLead, Depth: 3, Provider: reloadTestProvider, Model: reloadTestModel,
	}, session.Lead{ChiefSessionID: parent.ID}, session.SubagentCall{ID: child + "-start", SessionID: child, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	task := taskToolOf(t, c.getOrchestrator())

	tests := map[string]TaskParams{
		"start":  {Prompt: "p", SubagentType: config.AgentLead, Description: "d"},
		"resume": {Prompt: "p", Resume: "old-lead", Description: "d"},
	}
	for name, params := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := runTaskTool(t, task, parent.ID, params)
			require.True(t, resp.IsError)
			require.Equal(t, errOnlyChiefStartsLeads, resp.Content)
		})
	}
}

// markChief marks sessionID as the chief, as a --chief startup would.
func markChief(t *testing.T, env fakeEnv, sessionID string) {
	t.Helper()
	_, err := env.conn.ExecContext(t.Context(), `
INSERT INTO chief_session (id, session_id, updated_at) VALUES (1, ?, 0)
ON CONFLICT (id) DO UPDATE SET session_id = excluded.session_id`, sessionID)
	require.NoError(t, err)
}

// markLeadClosed marks the lead in sessionID closed at at, as a lead_close
// call that completed would.
func markLeadClosed(t *testing.T, env fakeEnv, sessionID string, at time.Time) {
	t.Helper()
	_, err := env.conn.ExecContext(t.Context(), `UPDATE leads SET closed_at = ? WHERE session_id = ?`, at.UnixMilli(), sessionID)
	require.NoError(t, err)
}

// newTestChild creates a task session under parentID and returns its ID.
func newTestChild(t *testing.T, env fakeEnv, parentID string) string {
	t.Helper()
	child, err := env.sessions.CreateTaskSession(t.Context(), "msg$$"+t.Name(), parentID, "child")
	require.NoError(t, err)
	return child.ID
}

func TestALeadWhoseCallRowCantBeWrittenLeavesNoLead(t *testing.T) {
	c, chief, _ := newChiefBackgroundCoordinator(t)
	logs := captureLogs(t)
	ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, chief.ID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, "msg-1")
	// The call's row can't be written: its ID is taken.
	require.NoError(t, c.sessions.CreateSubagentCall(ctx, session.SubagentCall{ID: "msg-1$$taken", SessionID: chief.ID, Kind: session.SubagentCallNew}))
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	input, err := json.Marshal(TaskParams{Prompt: "p", SubagentType: config.AgentLead, Description: "Fix the leak"})
	require.NoError(t, err)

	resp, err := task.Run(ctx, fantasy.ToolCall{ID: "taken", Name: TaskToolName, Input: string(input)})

	require.NoError(t, err)
	require.True(t, resp.IsError, resp.Content)
	leads, err := c.sessions.ChiefLeads(t.Context(), chief.ID, true)
	require.NoError(t, err)
	require.Empty(t, leads, "no lead that never started is left to block --fresh")
	_, err = c.sessions.GetSubagentByHandle(t.Context(), chief.ID, "fix-the-leak")
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.NotContains(t, logs.String(), "Failed to delete", "the session was deleted")
}

func TestTheChiefsSectionNamesOnlyItsTasksParameters(t *testing.T) {
	t.Parallel()
	for _, absent := range []string{"subagent_type", "run_in_background", "model="} {
		require.NotContains(t, chiefSection, absent, "the chief's task has no such parameter")
	}
}

// failingLeadStart fails to store a lead's identity, after the lead's
// session is created.
type failingLeadStart struct {
	session.Service
	created atomic.Value
}

func (f *failingLeadStart) CreateTaskSession(ctx context.Context, toolCallID, parentSessionID, title string) (session.Session, error) {
	sess, err := f.Service.CreateTaskSession(ctx, toolCallID, parentSessionID, title)
	if err == nil {
		f.created.Store(sess.ID)
	}
	return sess, err
}

func (f *failingLeadStart) CreateLeadSubagent(context.Context, session.Subagent, session.Lead, session.SubagentCall) (session.Subagent, error) {
	return session.Subagent{}, errors.New("database is locked")
}

func TestALeadThatFailsToStartLeavesNoSession(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env, asChief)
	store, _ := newJobEventsStore()
	c.jobEvents = store
	c.lifetime = t.Context()
	WithBackgroundTasks(testInstanceID, func() bool { return true })(c)
	failing := &failingLeadStart{Service: env.sessions}
	c.sessions = failing
	chief, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	c.cfg.Overrides().ChiefSessionID = chief.ID
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)

	resp := runTaskTool(t, task, chief.ID, TaskParams{Prompt: "fix it", SubagentType: config.AgentLead, Description: "Fix the leak"})

	require.True(t, resp.IsError, resp.Content)
	created, _ := failing.created.Load().(string)
	require.NotEmpty(t, created)
	_, err = env.sessions.Get(t.Context(), created)
	require.ErrorIs(t, err, sql.ErrNoRows)
}

// undeletableLeadStart also fails to delete the session it created.
type undeletableLeadStart struct {
	*failingLeadStart
}

func (undeletableLeadStart) Delete(context.Context, string) error {
	return errors.New("database is locked")
}

// Not parallel: it captures the default logger.
func TestALeadSessionThatCantBeCleanedUpIsLogged(t *testing.T) {
	logs := captureLogs(t)
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env, asChief)
	store, _ := newJobEventsStore()
	c.jobEvents = store
	c.lifetime = t.Context()
	WithBackgroundTasks(testInstanceID, func() bool { return true })(c)
	c.sessions = undeletableLeadStart{&failingLeadStart{Service: env.sessions}}
	chief, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	c.cfg.Overrides().ChiefSessionID = chief.ID
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)

	resp := runTaskTool(t, task, chief.ID, TaskParams{Prompt: "fix it", SubagentType: config.AgentLead, Description: "Fix the leak"})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, logs.String(), "Failed to delete a subagent session that failed to start")
}

// failingGet fails to load session id once armed.
type failingGet struct {
	session.Service
	id    string
	armed atomic.Bool
}

func (f *failingGet) Get(ctx context.Context, id string) (session.Session, error) {
	if id == f.id && f.armed.Load() {
		return session.Session{}, errors.New("database is locked")
	}
	return f.Service.Get(ctx, id)
}

func TestALeadCallFailsWhenItsParentCantBeLoaded(t *testing.T) {
	t.Parallel()
	tests := map[string]func(f *leadQuestionFixture) chiefTaskParams{
		"a start": func(*leadQuestionFixture) chiefTaskParams {
			return chiefTaskParams{Prompt: "fix it", Description: "Fix another leak", Label: "Fix another leak"}
		},
		"a resume": func(f *leadQuestionFixture) chiefTaskParams {
			return chiefTaskParams{Prompt: "go on", Resume: f.handle, Description: "Fix the leak"}
		},
	}
	for name, params := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			failing := &failingGet{Service: f.env.sessions, id: f.chief.ID}
			failing.armed.Store(true)
			f.c.sessions = failing
			task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
			require.NoError(t, err)
			input, err := json.Marshal(params(f))
			require.NoError(t, err)
			ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, f.chief.ID)
			ctx = context.WithValue(ctx, tools.MessageIDContextKey, "msg-1")

			_, err = task.Run(ctx, fantasy.ToolCall{ID: "call-" + name, Name: TaskToolName, Input: string(input)})

			require.ErrorContains(t, err, "database is locked")
		})
	}
}

func TestDisabledToolsHideTheChiefsNoteEdit(t *testing.T) {
	t.Parallel()
	cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
	require.NoError(t, err)
	asChief(cfg)
	cfg.Config().MCP = nil
	cfg.Config().Options.DisabledTools = []string{tools.NoteEditToolName}
	c := &coordinator{cfg: cfg}

	built, _, err := c.buildToolsWithState(t.Context(), config.Agent{ID: config.AgentOrchestrator}, chiefDepth, nil, nil, nil, nil, nil)
	require.NoError(t, err)

	require.NotEmpty(t, built)
	for _, tool := range built {
		require.NotEqual(t, tools.NoteEditToolName, tool.Info().Name)
	}
}
