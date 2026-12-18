package model

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

func TestCommandsLoadedWarnsAboutBrokenCommands(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	loaded := commandsLoaded([]commands.CustomCommand{
		{ID: "ok", Name: "ok"},
		{ID: "project:demo", Name: "demo", Description: "Demo", Problems: []string{"workflow commands were removed"}},
		{ID: "other", Name: "other", Problems: []string{"something else"}},
	})
	infos := f.run(func() tea.Msg { return loaded })

	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "/demo: workflow commands were removed")
	require.Contains(t, infos[0].Msg, "/other: something else", "every command with problems is listed")
	require.NotContains(t, infos[0].Msg, "/ok")

	var desc string
	for _, item := range f.u.buildSlashACItems() {
		if item.Name == "demo" {
			desc = item.Description
		}
	}
	require.Equal(t, "Demo (broken)", desc)
}

func TestCommandsLoadedWithoutProblemsDoNotWarn(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	infos := f.run(func() tea.Msg {
		return commandsLoaded([]commands.CustomCommand{{ID: "ok", Name: "ok"}})
	})
	require.Empty(t, infos)
	require.Len(t, f.u.customCommands, 1)
}

func TestConfigReloadWarnsAboutBrokenCommands(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		report   workspace.ReloadReport
		wantType util.InfoType
	}{
		"reloaded":      {wantType: util.InfoTypeWarn},
		"config failed": {report: workspace.ReloadReport{ConfigErr: errors.New("bad json")}, wantType: util.InfoTypeError},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUIFixture(t)
			infos := f.run(f.u.handleConfigReloaded(configReloadedMsg{
				Report: tc.report,
				CustomCommands: []commands.CustomCommand{
					{Name: "demo", Problems: []string{"workflow commands were removed"}},
				},
			}))
			require.Len(t, infos, 1)
			require.Equal(t, tc.wantType, infos[0].Type)
			require.Contains(t, infos[0].Msg, "/demo: workflow commands were removed")
			require.Contains(t, infos[0].Msg, "reload")
		})
	}
}

// workflowCommand still sets the removed workflow: key, so it loads with
// a problem.
var workflowCommand = commands.CustomCommand{
	ID: "project:zz-routing-demo", Name: "zz-routing-demo", Problems: []string{"workflow commands were removed"},
}

func TestInitialCommandLoadReadsTheWorkspacesCommands(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.ws.commands = []commands.CustomCommand{workflowCommand}
	infos := f.run(f.u.loadCustomCommands())

	require.Equal(t, []commands.CustomCommand{workflowCommand}, f.u.customCommands)
	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "zz-routing-demo: workflow commands were removed")
}

func TestConfigReloadReadsTheWorkspacesCommands(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.ws.commands = []commands.CustomCommand{workflowCommand}
	msg, ok := f.u.runConfigReload().(configReloadedMsg)
	require.True(t, ok)
	infos := f.run(f.u.handleConfigReloaded(msg))

	require.Equal(t, []commands.CustomCommand{workflowCommand}, f.u.customCommands)
	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "zz-routing-demo: workflow commands were removed")
}

// A commands.changed from the server reloads both the custom commands and
// the MCP prompts through the workspace.
func TestCommandsChangedReloadsCommandsAndPrompts(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.ws.commands = []commands.CustomCommand{{ID: "fix", Name: "fix"}}
	f.ws.prompts = []commands.MCPPrompt{{ID: "srv:p", PromptID: "p", ClientID: "srv"}}
	_, cmd := f.u.Update(pubsub.Event[workspace.CommandsChanged]{Type: pubsub.UpdatedEvent})
	f.run(cmd)

	require.Equal(t, f.ws.commands, f.u.customCommands)
	require.Equal(t, f.ws.prompts, f.u.mcpPrompts)
}

// A command with problems is refused from the slash line and the palette,
// with or without named arguments, and never reaches the model.
func TestABrokenCommandIsNeverSentAsAPrompt(t *testing.T) {
	t.Parallel()

	broken := commands.CustomCommand{
		ID: "project:broken", Name: "broken", Content: "", Problems: []string{"workflow commands were removed"},
	}
	withArgs := broken
	withArgs.Content = "Fix $TARGET."
	withArgs.Arguments = []commands.Argument{{ID: "TARGET", Title: "TARGET", Required: true}}

	tests := map[string]struct {
		cmd commands.CustomCommand
		run func(f *uiFixture) []util.InfoMsg
	}{
		"slash":                {cmd: broken, run: func(f *uiFixture) []util.InfoMsg { return f.submit("/broken") }},
		"slash with arguments": {cmd: withArgs, run: func(f *uiFixture) []util.InfoMsg { return f.submit("/broken the loop") }},
		"palette": {cmd: broken, run: func(f *uiFixture) []util.InfoMsg {
			return f.dialogAction(dialog.ActionRunCustomCommand{Name: "broken", Problems: broken.Problems})
		}},
		"palette with arguments": {cmd: withArgs, run: func(f *uiFixture) []util.InfoMsg {
			return f.dialogAction(dialog.ActionRunCustomCommand{
				Name: "broken", Content: withArgs.Content, Arguments: withArgs.Arguments, Problems: withArgs.Problems,
			})
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUIFixture(t)
			f.u.customCommands = append(f.u.customCommands, tc.cmd)
			infos := tc.run(f)
			require.Empty(t, f.ws.runs, "nothing is sent to the model")
			require.False(t, f.u.dialog.ContainsDialog(dialog.ArgumentsID), "no arguments are asked for")
			require.Equal(t, []util.InfoMsg{{Type: util.InfoTypeError, Msg: "/broken can't run: workflow commands were removed"}}, infos)
		})
	}
}

// A refused command stays in the editor, so the user can fix or clear it.
func TestARefusedSlashCommandStaysInTheEditor(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.customCommands = append(f.u.customCommands, commands.CustomCommand{
		ID: "project:broken", Name: "broken", Problems: []string{"workflow commands were removed"},
	})
	f.submit("/broken plans/x.md")
	require.Equal(t, "/broken plans/x.md", f.u.textarea.Value())
}

func TestTypedPromptCommandAsksForItsNamedArguments(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		line     string
		wantSent string
	}{
		"none given inline": {line: "/fix", wantSent: "Fix  in auth."},
		"given inline":      {line: "/fix the retry loop", wantSent: "Fix the retry loop in auth."},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUIFixture(t)
			f.u.customCommands = append(f.u.customCommands, commands.CustomCommand{
				ID: "user:fix", Name: "fix", Content: "Fix $ARGUMENTS in $TARGET.", Location: "/cmds/fix/COMMAND.md",
				Arguments: []commands.Argument{{ID: "TARGET", Title: "TARGET", Required: true}},
			})

			f.submit(tc.line)
			require.True(t, f.u.dialog.ContainsDialog(dialog.ArgumentsID), "typing the command opens its arguments dialog")
			require.Empty(t, f.ws.runs, "nothing is sent before the arguments are filled")

			f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
			require.Empty(t, f.ws.runs, "enter on the prefilled $ARGUMENTS field moves on to the named one")
			for _, r := range "auth" {
				f.press(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			f.press(tea.KeyPressMsg{Code: tea.KeyEnter})

			require.False(t, f.u.dialog.ContainsDialog(dialog.ArgumentsID))
			require.Len(t, f.ws.runs, 1)
			require.Contains(t, f.ws.runs[0], tc.wantSent)
			require.NotContains(t, f.ws.runs[0], "$TARGET")
			require.NotContains(t, f.ws.runs[0], "$ARGUMENTS")
		})
	}
}

func TestTypedPromptCommandWithoutNamedArgumentsSendsStraightAway(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.customCommands = append(f.u.customCommands, commands.CustomCommand{
		ID: "user:fix", Name: "fix", Content: "Fix $ARGUMENTS.",
	})
	f.submit("/fix")
	require.False(t, f.u.dialog.HasDialogs())
	require.Len(t, f.ws.runs, 1)
	require.Contains(t, f.ws.runs[0], "Fix .")
}

func TestTypedCommandArgumentsDialogLeavesTheFrontDialogOpen(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.customCommands = append(f.u.customCommands, commands.CustomCommand{
		ID: "user:fix", Name: "fix", Content: "Fix $TARGET.",
		Arguments: []commands.Argument{{ID: "TARGET", Title: "TARGET", Required: true}},
	})
	f.u.dialog.OpenDialog(&stubDialog{id: "front"})
	require.NotNil(t, f.u.tryExecuteSlashCommand("/fix"), "a matched command is never sent as a prompt")
	require.True(t, f.u.dialog.ContainsDialog("front"))
	require.True(t, f.u.dialog.ContainsDialog(dialog.ArgumentsID))
}

// errorRecorder is a slog handler that keeps error records.
type errorRecorder struct{ errors []string }

func (*errorRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *errorRecorder) Handle(_ context.Context, rec slog.Record) error {
	if rec.Level >= slog.LevelError {
		r.errors = append(r.errors, rec.Message)
	}
	return nil
}

func (r *errorRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *errorRecorder) WithGroup(string) slog.Handler      { return r }

// Not parallel: it swaps the default logger.
func TestLoadingCommandsLogsOnlyAFailure(t *testing.T) {
	tests := map[string]struct {
		err        error
		wantErrors int
	}{
		"loaded": {},
		"failed": {err: errors.New("bad plugin dir"), wantErrors: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			rec := &errorRecorder{}
			prev := slog.Default()
			slog.SetDefault(slog.New(rec))
			t.Cleanup(func() { slog.SetDefault(prev) })

			f := newUIFixture(t)
			f.ws.commands = []commands.CustomCommand{workflowCommand}
			f.ws.commandsErr = tc.err
			got := loadCommands(f.u.com)
			require.Len(t, rec.errors, tc.wantErrors)
			require.Equal(t, f.ws.commands, got)
		})
	}
}
