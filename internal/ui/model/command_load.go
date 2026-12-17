package model

import (
	"fmt"
	"log/slog"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// loadCommands loads the custom commands through the workspace. It does IO,
// so call it from a command.
func loadCommands(com *common.Common) []commands.CustomCommand {
	cmds, err := com.Workspace.CustomCommands()
	if err != nil {
		slog.Error("Failed to load custom commands", "error", err)
	}
	return cmds
}

// commandsLoaded delivers freshly loaded commands, with a warning beside
// them when some won't run, so the userCommandsLoadedMsg case in update
// needs no warning of its own.
func commandsLoaded(cmds []commands.CustomCommand) tea.Msg {
	loaded := userCommandsLoadedMsg{Commands: cmds}
	warning := brokenCommandsWarning(cmds)
	if warning == "" {
		return loaded
	}
	return tea.Batch(func() tea.Msg { return loaded }, util.ReportWarn(warning))()
}

// brokenCommandsWarning describes the commands that won't run, or returns
// "" when there are none.
func brokenCommandsWarning(cmds []commands.CustomCommand) string {
	var problems []string
	for _, cmd := range cmds {
		if len(cmd.Problems) == 0 {
			continue
		}
		problems = append(problems, fmt.Sprintf("/%s: %s", cmd.SlashName(), strings.Join(cmd.Problems, "; ")))
	}
	if len(problems) == 0 {
		return ""
	}
	return "Broken commands: " + strings.Join(problems, " · ")
}

// refuseBrokenCommand reports why the command name, which has problems,
// won't run.
func refuseBrokenCommand(name string, problems []string) tea.Cmd {
	return util.ReportError(fmt.Errorf("/%s can't run: %s", name, strings.Join(problems, "; ")))
}
