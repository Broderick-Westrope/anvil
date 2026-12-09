package model

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"github.com/Broderick-Westrope/anvil/internal/commands"
)

const (
	// chiefUserOnlyMsg refuses a user-only command in the chief window.
	chiefUserOnlyMsg = "This runs in an ordinary Anvil window, not the chief's"
	// chiefWrapMsg refuses /wrap there, which has a better alternative.
	chiefWrapMsg = "The chief session isn't wrapped; close its leads instead"
	// chiefRequestCloseMsg refuses arguments that would end the request.
	chiefRequestCloseMsg = "Arguments for the chief can't contain " + commands.CommandRequestClose
)

// chiefRefusedBuiltins are the built-in commands the chief window refuses,
// which its slash picker leaves out.
var chiefRefusedBuiltins = []string{"new", "sessions"}

// withoutChiefRefusedKeys is binds without the keys the chief window
// refuses: a new session and switching sessions.
func (m *UI) withoutChiefRefusedKeys(binds [][]key.Binding) [][]key.Binding {
	refused := [][]string{m.keyMap.Chat.NewSession.Keys(), m.keyMap.Sessions.Keys()}
	for i, col := range binds {
		binds[i] = slices.DeleteFunc(col, func(b key.Binding) bool {
			return slices.ContainsFunc(refused, func(keys []string) bool { return slices.Equal(keys, b.Keys()) })
		})
	}
	return binds
}

// inChiefWindow reports whether the composer sends to the chief.
func (m *UI) inChiefWindow() bool {
	chief := m.com.Workspace.ChiefSessionID()
	return chief != "" && (m.session == nil || m.session.ID == chief)
}

// chiefStartsLead reports whether the chief window sends cmd to the chief
// as a request to start a lead on it, rather than expanded for it to follow.
func (m *UI) chiefStartsLead(cmd commands.CustomCommand) bool {
	return m.inChiefWindow() && !cmd.ChiefFollow
}

// chiefCommandRefusal is the info message refusing cmd with rawArgs in the
// chief window, or "" when the chief can be asked to start a lead on it.
func chiefCommandRefusal(cmd commands.CustomCommand, rawArgs string) string {
	switch {
	case cmd.UserOnly && cmd.ItemName() == "wrap":
		return chiefWrapMsg
	case cmd.UserOnly:
		return chiefUserOnlyMsg
	case len(cmd.Arguments) > 0:
		return fmt.Sprintf("/%s has named arguments, which the chief can't pass to a lead; run it in an ordinary Anvil window", cmd.SlashName())
	case strings.Contains(rawArgs, commands.CommandRequestClose):
		return chiefRequestCloseMsg
	}
	return ""
}

// paletteCommand is the loaded command the palette's action named, so its
// frontmatter keys apply, or one built from the action when none is.
func (m *UI) paletteCommand(name string, fallback commands.CustomCommand) commands.CustomCommand {
	i := slices.IndexFunc(m.customCommands, func(cmd commands.CustomCommand) bool { return cmd.SlashName() == name })
	if i < 0 {
		return fallback
	}
	return m.customCommands[i]
}
