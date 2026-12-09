package model

import (
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
)

const rawArgumentsID = "ARGUMENTS"

const customCommandArgsTitle = "Custom Command Arguments"

// openCustomCommandArgs opens the arguments dialog for a typed command in
// front of whatever is already open, with rawArgs as the starting value
// for $ARGUMENTS.
func (m *UI) openCustomCommandArgs(action dialog.ActionRunCustomCommand, rawArgs string) {
	args := customCommandDialogArguments(action)
	for i := range args {
		if args[i].ID == rawArgumentsID {
			args[i].DefaultValue = rawArgs
		}
	}
	m.dialog.OpenDialog(dialog.NewArguments(m.com, customCommandArgsTitle, customCommandArgsDescription(action), args, action))
}

// customCommandArgsDescription says where the dialog's fields come from,
// since a $NAME placeholder is easy to write by accident, for instance when
// a command mentions an environment variable.
func customCommandArgsDescription(action dialog.ActionRunCustomCommand) string {
	if action.Location == "" {
		return "Each field fills a $NAME placeholder in the command"
	}
	return "Each field fills a $NAME placeholder in " + action.Location
}

func customCommandNeedsArgumentDialog(action dialog.ActionRunCustomCommand) bool {
	return action.Args == nil && (len(action.Arguments) > 0 || strings.Contains(action.Content, "$ARGUMENTS"))
}

func customCommandDialogArguments(action dialog.ActionRunCustomCommand) []commands.Argument {
	args := make([]commands.Argument, 0, len(action.Arguments)+1)
	if strings.Contains(action.Content, "$ARGUMENTS") && !hasArgument(action.Arguments, rawArgumentsID) {
		args = append(args, commands.Argument{
			ID:          rawArgumentsID,
			Title:       "Arguments",
			Description: "Raw arguments to substitute for $ARGUMENTS.",
		})
	}
	args = append(args, action.Arguments...)
	return args
}

// splitCustomCommandArgs splits the dialog's values into the raw
// $ARGUMENTS and the named arguments.
func splitCustomCommandArgs(args map[string]string) (string, map[string]string) {
	namedArgs := make(map[string]string, len(args))
	for name, value := range args {
		if name != rawArgumentsID {
			namedArgs[name] = value
		}
	}
	return args[rawArgumentsID], namedArgs
}

// customCommandOf is the command action runs, named as it was invoked.
func customCommandOf(action dialog.ActionRunCustomCommand) commands.CustomCommand {
	return commands.CustomCommand{
		Name: action.Name, Content: action.Content, Arguments: action.Arguments,
		Skills: action.Skills, Location: action.Location, Problems: action.Problems,
	}
}

func hasArgument(args []commands.Argument, id string) bool {
	for _, arg := range args {
		if arg.ID == id {
			return true
		}
	}
	return false
}
