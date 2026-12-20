package model

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// actionDetail opens or closes every turn's folded actions in the chat on
// screen at once: A in chat focus and a palette entry. Each turn keeps
// its own state, so space or enter on one line still toggles just that
// turn. tui.expand_actions only sets how turns start. Its help shows with
// a selected summary line (UI.selectedItemBindings), not in the full
// help's main column, since A does nothing in the editor.
type actionDetail struct {
	host featureHost
	com  *common.Common
}

func newActionDetail(host featureHost, com *common.Common) *actionDetail {
	return &actionDetail{host: host, com: com}
}

// toggle opens or closes every turn.
func (a *actionDetail) toggle() tea.Cmd {
	open, ok := a.host.ToggleAllFolds()
	switch {
	case !ok:
		return util.ReportInfo("No folded actions here")
	case open:
		return util.ReportInfo("Expanded every turn's actions")
	default:
		return util.ReportInfo("Folded every turn's actions")
	}
}

// PaletteEntries implements paletteFeature.
func (a *actionDetail) PaletteEntries() []*dialog.CommandItem {
	shortcut := a.host.KeyMap().Chat.ToggleActionDetail.Help().Key
	return []*dialog.CommandItem{
		dialog.NewCommandItem(a.com.Styles, "toggle_action_detail", "Expand/collapse all actions", shortcut, dialog.ActionToggleActionDetail{}),
	}
}

// HandleAction implements feature.
func (a *actionDetail) HandleAction(action dialog.Action) (tea.Cmd, bool) {
	if _, ok := action.(dialog.ActionToggleActionDetail); !ok {
		return nil, false
	}
	a.host.Dialogs().CloseDialog(dialog.CommandsID)
	return a.toggle(), true
}

// HandleKey implements feature. A only toggles in chat focus, since in the
// editor it is a letter.
func (a *actionDetail) HandleKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if !a.host.ChatFocused() || !key.Matches(msg, a.host.KeyMap().Chat.ToggleActionDetail) {
		return nil, false
	}
	return a.toggle(), true
}

// Observe implements feature.
func (*actionDetail) Observe(tea.Msg) tea.Cmd { return nil }

// HandleMsg implements feature.
func (*actionDetail) HandleMsg(tea.Msg) (tea.Cmd, bool) { return nil, false }
