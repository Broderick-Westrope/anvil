package model

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

type foldToggle struct {
	host featureHost
	com  *common.Common
}

func newFoldToggle(host featureHost, com *common.Common) *foldToggle {
	return &foldToggle{host: host, com: com}
}

func (a *foldToggle) toggle() tea.Cmd {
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
func (a *foldToggle) PaletteEntries() []*dialog.CommandItem {
	shortcut := a.host.KeyMap().Chat.ToggleAllFolds.Help().Key
	return []*dialog.CommandItem{
		dialog.NewCommandItem(a.com.Styles, "toggle_all_folds", "Expand/collapse all actions", shortcut, dialog.ActionToggleAllFolds{}),
	}
}

// HelpBindings implements helpFeature.
func (a *foldToggle) HelpBindings() []key.Binding {
	return []key.Binding{a.host.KeyMap().Chat.ToggleAllFolds}
}

// HandleAction implements feature.
func (a *foldToggle) HandleAction(action dialog.Action) (tea.Cmd, bool) {
	if _, ok := action.(dialog.ActionToggleAllFolds); !ok {
		return nil, false
	}
	a.host.Dialogs().CloseDialog(dialog.CommandsID)
	return a.toggle(), true
}

// HandleKey implements feature. A only toggles in chat focus, since in the
// editor it is a letter.
func (a *foldToggle) HandleKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if !a.host.ChatFocused() || !key.Matches(msg, a.host.KeyMap().Chat.ToggleAllFolds) {
		return nil, false
	}
	return a.toggle(), true
}

// Observe implements feature.
func (*foldToggle) Observe(tea.Msg) tea.Cmd { return nil }

// HandleMsg implements feature.
func (*foldToggle) HandleMsg(tea.Msg) (tea.Cmd, bool) { return nil, false }
