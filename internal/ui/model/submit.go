package model

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
)

// submitInput routes what the user submitted, from the composer or as a
// parked item from the queue dialog: quitting, reloading, a slash command,
// or a prompt with chips' skills rendered in front of it. It reports
// whether input was consumed; quitting and reloading leave the composer's
// attachments in place, so a refused or cancelled one keeps them.
func (m *UI) submitInput(input agent.QueuedInput, chips []attachments.SkillAttachment) (tea.Cmd, bool) {
	value := input.Text
	if value == "exit" || value == "quit" {
		return m.openQuitDialog(), false
	}
	// Handled before the slash-command path, which drops attachments.
	if value == "/"+reloadInstanceCommand {
		return m.startReloadInstance(), false
	}
	if cmd := m.executeSlashCommand(value, chips, input.EndsEdit); cmd != nil {
		return cmd, true
	}
	// Prepend skill content to the user message. Uses the same XML format
	// as the command/slash-AC skill paths.
	if len(chips) > 0 {
		var parts []string
		for _, skill := range chips {
			parts = append(parts, skills.FormatContentXML(skill.Name, skill.Instructions))
		}
		value = strings.Join(parts, "\n\n") + "\n\n" + value
	}
	return m.sendInput(value, input), true
}
