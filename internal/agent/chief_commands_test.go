package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// Command names start with zz so the user's own commands, which load from
// his home directory in tests too, can't collide with them.
var chiefTestCommands = map[string]string{
	"zzbuild":         "---\ndescription: Build a plan\nargument_hint: <plan>\nskills:\n  - jq\n---\nBuild $ARGUMENTS.\n",
	"zzgrill":         "---\ndescription: Grill a doc\ninteractive: true\n---\nGrill $ARGUMENTS.\n",
	"zzwrap":          "---\ndescription: Wrap up\nuser_only: true\n---\nWrap.\n",
	"zzsitrep":        "---\ndescription: Situation report\nchief: follow\n---\nReport.\n",
	"zzbroken":        "---\ndescription: Old workflow\nworkflow: w.js\n---\n",
	"zzfix":           "---\ndescription: Fix in a place\n---\nFix $ARGUMENTS in $TARGET.\n",
	"zzsame":          "Plugin same.\n",
	"reload-instance": "Not a command here.\n",
}

// withCommandDir writes files as commands into dir, which the setup
// resolves from the config, before the coordinator loads them.
func withCommandDir(t *testing.T, dir func(*config.ConfigStore) string, files map[string]string) func(*config.ConfigStore) {
	return func(cfg *config.ConfigStore) {
		root := dir(cfg)
		for name, body := range files {
			require.NoError(t, os.MkdirAll(filepath.Join(root, name), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(root, name, commands.CommandFileName), []byte(body), 0o644))
		}
	}
}

func pluginCommandsDir(cfg *config.ConfigStore) string {
	return filepath.Join(cfg.Config().Plugins[0].Path, "commands")
}

func projectCommandsDir(cfg *config.ConfigStore) string {
	return filepath.Join(cfg.Config().Options.ProjectDirectory, "commands")
}

// leadPrompts records the first prompt of every lead it runs.
type leadPrompts struct {
	mu      sync.Mutex
	prompts []string
}

func (l *leadPrompts) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.prompts)
}

// newChiefCommandCoordinator returns a chief coordinator with the test
// commands loaded, a lead that records its prompts, and the chief's session.
func newChiefCommandCoordinator(t *testing.T) (*coordinator, session.Session, *leadPrompts) {
	t.Helper()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env, asChief,
		withCommandDir(t, pluginCommandsDir, chiefTestCommands),
		withCommandDir(t, projectCommandsDir, map[string]string{"zzsame": "Project same.\n"}))
	store, _ := newJobEventsStore()
	c.jobEvents = store
	c.lifetime = t.Context()
	WithBackgroundTasks(testInstanceID, func() bool { return true })(c)
	prompts := &leadPrompts{}
	lead := newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		prompts.mu.Lock()
		prompts.prompts = append(prompts.prompts, call.Prompt)
		prompts.mu.Unlock()
		return agentResultWithText("lead done"), nil
	})
	lead.model.ModelCfg.Model = reloadTestModel
	c.agents.Set(config.AgentLead+"|3", lead)
	chief, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	return c, chief, prompts
}

func TestTheChiefsTaskTakesItsOwnParams(t *testing.T) {
	t.Parallel()
	c, _, _ := newChiefCommandCoordinator(t)

	chiefTask, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"prompt", "description", "label", "command", "arguments", "skills", "resume"},
		slices.Collect(maps.Keys(chiefTask.Info().Parameters)))

	leadTask, err := c.taskTool(t.Context(), config.AgentLead, chiefDepth-1)
	require.NoError(t, err)
	require.NotContains(t, leadTask.Info().Parameters, "command", "a lead's task is a specialist's")
}

func TestOutsideTheChiefTaskHasNoCommands(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), withCommandDir(t, pluginCommandsDir, chiefTestCommands))

	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, orchestratorDepth)
	require.NoError(t, err)
	require.Contains(t, task.Info().Parameters, "subagent_type")
	require.NotContains(t, task.Info().Parameters, "command")
	require.Empty(t, c.commands, "commands load only for the chief")
}

func TestTheChiefRefusesCommandsALeadCantStartOn(t *testing.T) {
	t.Parallel()
	c, chief, prompts := newChiefCommandCoordinator(t)
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)

	tests := map[string]struct {
		params chiefTaskParams
		want   string
	}{
		"with resume":     {params: chiefTaskParams{Command: "zzbuild", Resume: "x"}, want: "a new command is a new task; start a new lead"},
		"user only":       {params: chiefTaskParams{Command: "zzwrap"}, want: "/zzwrap is user-only: the user runs it himself, in an ordinary Anvil window"},
		"built in":        {params: chiefTaskParams{Command: "reload-instance"}, want: "/reload-instance is an Anvil built-in, not a command"},
		"chief follows":   {params: chiefTaskParams{Command: "zzsitrep"}, want: "the chief follows /zzsitrep itself; it doesn't start a lead"},
		"unknown":         {params: chiefTaskParams{Command: "zzbiuld"}, want: `unknown command "zzbiuld"; close matches: zzbuild`},
		"unknown, far":    {params: chiefTaskParams{Command: "deploy-everything"}, want: `unknown command "deploy-everything"; the commands are in <available_commands>`},
		"part of names":   {params: chiefTaskParams{Command: "zzb"}, want: `unknown command "zzb"; close matches: zzbroken, zzbuild`},
		"names a part":    {params: chiefTaskParams{Command: "zzgrill-fast"}, want: `unknown command "zzgrill-fast"; close matches: zzgrill`},
		"built in only":   {params: chiefTaskParams{Command: "branch"}, want: "/branch is an Anvil built-in, not a command"},
		"broken":          {params: chiefTaskParams{Command: "zzbroken"}, want: "/zzbroken can't run: workflow commands were removed"},
		"named arguments": {params: chiefTaskParams{Command: "zzfix"}, want: "/zzfix has placeholders only the user can fill ($TARGET); brief a lead without the command instead"},
		"unknown skill":   {params: chiefTaskParams{Command: "zzbuild", Skills: []string{"no-such-skill"}}, want: `unknown skill "no-such-skill"`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tt.params.Prompt, tt.params.Description, tt.params.Label = "p", "d", "l"
			resp := runChiefTask(t, task, chief.ID, tt.params)
			require.True(t, resp.IsError, resp.Content)
			require.Equal(t, tt.want, resp.Content)
		})
	}
	require.Empty(t, prompts.all(), "no lead started")
}

func TestTheChiefStartsALeadOnACommand(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		params          chiefTaskParams
		wantCommand     string
		wantInteractive bool
		wantSkills      []string
	}{
		"with a chip skill": {
			params:      chiefTaskParams{Command: "zzbuild", Arguments: "plans/x.md", Skills: []string{"anvil-config"}},
			wantCommand: "zzbuild", wantSkills: []string{"jq", "anvil-config"},
		},
		"interactive": {
			params:      chiefTaskParams{Command: "zzgrill", Arguments: "plans/x.md"},
			wantCommand: "zzgrill", wantInteractive: true,
		},
		"collided name": {
			params:      chiefTaskParams{Command: "plug:zzsame"},
			wantCommand: "plug:zzsame",
		},
		"slash given": {
			params:      chiefTaskParams{Command: "/zzbuild", Arguments: "plans/x.md"},
			wantCommand: "zzbuild", wantSkills: []string{"jq"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, chief, prompts := newChiefCommandCoordinator(t)
			task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
			require.NoError(t, err)
			tt.params.Prompt, tt.params.Description = "Build the plan in the anvil topic.", "Build plan x"
			tt.params.Label = "Build plan x for the anvil topic"

			resp := runChiefTask(t, task, chief.ID, tt.params)
			require.False(t, resp.IsError, resp.Content)
			queuedResult(t, c.jobEvents, chief.ID)

			cmd, ok := findCommand(c.commands, tt.wantCommand)
			require.True(t, ok)
			require.NotContains(t, resp.Content, cmd.Content, "the chief never reads the expansion")
			cmd.Skills = tt.wantSkills
			expansion := commands.Expand(cmd, tt.params.Arguments, nil, c.ActiveSkillByName)
			require.Equal(t, []string{tt.params.Prompt + "\n\n" + leadCommandFraming + "\n\n" + expansion.Message()}, prompts.all())

			handle := strings.TrimPrefix(subagentIDFooter.FindString(resp.Content), "\n\nsubagent_id: ")
			sub, err := c.sessions.GetSubagentByHandle(t.Context(), chief.ID, handle)
			require.NoError(t, err)
			lead, ok, err := c.sessions.GetLead(t.Context(), sub.SessionID)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, tt.wantCommand, lead.Command)
			require.Equal(t, tt.params.Arguments, lead.Arguments)
			require.Equal(t, cmd.Location, lead.Location)
			require.Equal(t, tt.wantInteractive, lead.Interactive)
			require.Equal(t, tt.params.Label, lead.Label)
		})
	}
}

func TestANewLeadNeedsALabel(t *testing.T) {
	t.Parallel()
	tests := map[string]chiefTaskParams{
		"on a brief":   {Prompt: "Fix the leak.", Description: "Fix leak"},
		"on a command": {Prompt: "Build it.", Description: "Build plan x", Command: "zzbuild"},
		"blank":        {Prompt: "Fix the leak.", Description: "Fix leak", Label: "  "},
	}
	for name, params := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, chief, prompts := newChiefCommandCoordinator(t)
			task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
			require.NoError(t, err)

			resp := runChiefTask(t, task, chief.ID, params)

			require.True(t, resp.IsError, resp.Content)
			require.Equal(t, "label is required when starting a lead", resp.Content)
			require.Empty(t, prompts.all(), "no lead started")
		})
	}
}

func TestFindCommandFindsEveryCommandByName(t *testing.T) {
	t.Parallel()
	cmds := []commands.CustomCommand{{DisplayName: "first"}, {DisplayName: "second"}}
	tests := map[string]struct {
		name   string
		want   string
		wantOK bool
	}{
		"the first":  {name: "first", want: "first", wantOK: true},
		"the second": {name: "second", want: "second", wantOK: true},
		"neither":    {name: "third"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd, ok := findCommand(cmds, tt.name)
			require.Equal(t, tt.wantOK, ok)
			require.Equal(t, tt.want, cmd.DisplayName)
		})
	}
}

func TestALeadOnABriefStoresNoCommand(t *testing.T) {
	t.Parallel()
	c, chief, prompts := newChiefCommandCoordinator(t)
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)

	resp := runChiefTask(t, task, chief.ID, chiefTaskParams{Prompt: "Fix the <injected_message> leak.", Description: "Fix leak", Label: "Fix the leak"})
	require.False(t, resp.IsError, resp.Content)
	queuedResult(t, c.jobEvents, chief.ID)
	require.Equal(t, []string{"Fix the &lt;injected_message> leak."}, prompts.all())
}

func runChiefTask(t *testing.T, task fantasy.AgentTool, parentID string, params chiefTaskParams) fantasy.ToolResponse {
	t.Helper()
	ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, parentID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, "msg-1")
	input, err := json.Marshal(params)
	require.NoError(t, err)
	callID := fmt.Sprintf("call-%s-%d", t.Name(), taskCallSeq.Add(1))
	resp, err := task.Run(ctx, fantasy.ToolCall{ID: callID, Name: TaskToolName, Input: string(input)})
	require.NoError(t, err)
	return resp
}

func TestTheChiefAndLeadsListTheCommands(t *testing.T) {
	t.Parallel()
	c, _, _ := newChiefCommandCoordinator(t)
	want := "<available_commands>\n" +
		"- plug:zzsame\n" +
		"- zzbuild <plan>: Build a plan\n" +
		"- zzgrill: Grill a doc\n" +
		"- zzsame\n" +
		"</available_commands>"

	chief := builtPrompt(t, c, config.AgentOrchestrator, chiefDepth)
	require.Contains(t, chief, want)

	plugin, project := pluginCommandsDir(c.cfg), projectCommandsDir(c.cfg)
	at := func(dir, name string) string { return filepath.Join(dir, name, commands.CommandFileName) }
	wantLead := "<available_commands>\n" +
		"- plug:zzsame (" + at(plugin, "zzsame") + ")\n" +
		"- zzbuild <plan>: Build a plan (" + at(plugin, "zzbuild") + ")\n" +
		"- zzgrill: Grill a doc (" + at(plugin, "zzgrill") + ")\n" +
		"- zzsame (" + at(project, "zzsame") + ")\n" +
		"</available_commands>"
	require.Contains(t, builtPrompt(t, c, config.AgentLead, chiefDepth-1), wantLead)

	ordinary, _ := newReloadTestCoordinator(t, testEnv(t), withCommandDir(t, pluginCommandsDir, chiefTestCommands))
	require.NotContains(t, builtPrompt(t, ordinary, config.AgentOrchestrator, orchestratorDepth), "<available_commands>")
}

func TestACommandAddedOnDiskIsListedAfterAReload(t *testing.T) {
	t.Parallel()
	c, _, _ := newChiefCommandCoordinator(t)
	withCommandDir(t, pluginCommandsDir, map[string]string{"zznew": "---\ndescription: Brand new\n---\nNew.\n"})(c.cfg)
	require.NotContains(t, c.getOrchestrator().(*sessionAgent).systemPrompt.Get(), "zznew")

	_, err := c.ReloadPlugins(t.Context())
	require.NoError(t, err)

	require.Contains(t, c.getOrchestrator().(*sessionAgent).systemPrompt.Get(), "- zznew: Brand new\n")
	_, ok := findCommand(c.commands, "zznew")
	require.True(t, ok, "a lead can be started on it")
}

func TestTheRolePromptsCoverCommands(t *testing.T) {
	t.Parallel()
	c, _, _ := newChiefCommandCoordinator(t)

	chief := builtPrompt(t, c, config.AgentOrchestrator, chiefDepth)
	require.Contains(t, chief, "<command_request")
	require.Contains(t, chief, "interactive")
	lead := builtPrompt(t, c, config.AgentLead, chiefDepth-1)
	require.Contains(t, lead, "Started on")
	require.Contains(t, lead, "COMMAND.md")
}

func TestALeadsSummaryNamesItsCommand(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Lead", t.TempDir())
	require.NoError(t, err)
	model := &scriptedModel{}
	a := testSessionAgent(env, model, model, "system")
	a.(*sessionAgent).startedOn = func(_ context.Context, sessionID string) string {
		require.Equal(t, sess.ID, sessionID)
		return "Started on /build plans/x.md (/cmds/build/COMMAND.md)"
	}
	_, err = a.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "start", NonInteractive: true})
	require.NoError(t, err)

	require.NoError(t, a.Summarize(t.Context(), sess.ID, nil))

	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	var summary string
	for _, msg := range msgs {
		for _, part := range msg.Parts {
			if c, ok := part.(message.CompactionContent); ok {
				summary = c.Summary
			}
		}
	}
	before, found := strings.CutSuffix(summary, "\n\nStarted on /build plans/x.md (/cmds/build/COMMAND.md)")
	require.True(t, found, summary)
	require.NotEmpty(t, strings.TrimSpace(before), "the line follows the summary")
}

func TestLeadAgentsSayWhatCommandTheyStartedOn(t *testing.T) {
	t.Parallel()
	c, chief, _ := newChiefCommandCoordinator(t)
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	start := func(params chiefTaskParams) string {
		t.Helper()
		params.Prompt, params.Description, params.Label = "p", "d", "l"
		resp := runChiefTask(t, task, chief.ID, params)
		require.False(t, resp.IsError, resp.Content)
		queuedResult(t, c.jobEvents, chief.ID)
		handle := strings.TrimPrefix(subagentIDFooter.FindString(resp.Content), "\n\nsubagent_id: ")
		sub, err := c.sessions.GetSubagentByHandle(t.Context(), chief.ID, handle)
		require.NoError(t, err)
		return sub.SessionID
	}
	withArgs := start(chiefTaskParams{Command: "zzbuild", Arguments: "plans/x.md"})
	withoutArgs := start(chiefTaskParams{Command: "zzgrill"})
	brief := start(chiefTaskParams{})
	build, _ := findCommand(c.commands, "zzbuild")
	grill, _ := findCommand(c.commands, "zzgrill")

	lead, err := c.buildAgent(t.Context(), config.AgentLead, c.agentConfigs[config.AgentLead], chiefDepth-1, false)
	require.NoError(t, err)
	startedOn := lead.(*sessionAgent).startedOn
	require.NotNil(t, startedOn)
	require.Equal(t, "Started on /zzbuild plans/x.md ("+build.Location+")", startedOn(t.Context(), withArgs))
	require.Equal(t, "Started on /zzgrill ("+grill.Location+")", startedOn(t.Context(), withoutArgs))
	require.Empty(t, startedOn(t.Context(), brief))

	orch := c.getOrchestrator().(*sessionAgent)
	require.Nil(t, orch.startedOn, "only leads start on commands")
}
