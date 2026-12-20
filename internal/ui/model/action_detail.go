package model

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// actionDetailWorkspace is what actionDetail needs of the workspace.
type actionDetailWorkspace interface {
	SetExpandActions(scope config.Scope, enabled bool) error
}

// actionDetail toggles tui.expand_actions: with it on, no turn folds its
// actions under the reply. A in chat focus and a palette entry flip it,
// every chat re-lays out at once, and the choice persists.
type actionDetail struct {
	host featureHost
	com  *common.Common
	ws   actionDetailWorkspace
	on   bool
}

func newActionDetail(host featureHost, com *common.Common, ws actionDetailWorkspace) *actionDetail {
	return &actionDetail{host: host, com: com, ws: ws, on: configExpandActions(com)}
}

// toggle flips the setting in every chat and persists it.
func (a *actionDetail) toggle() tea.Cmd {
	a.on = !a.on
	a.host.SetExpandActions(a.on)
	if err := a.ws.SetExpandActions(config.ScopeGlobal, a.on); err != nil {
		return util.ReportError(err)
	}
	if a.on {
		return util.ReportInfo("Showing every turn's actions")
	}
	return util.ReportInfo("Folding each turn's actions under its reply")
}

// PaletteEntries implements paletteFeature.
func (a *actionDetail) PaletteEntries() []*dialog.CommandItem {
	shortcut := a.host.KeyMap().Chat.ToggleActionDetail.Help().Key
	return []*dialog.CommandItem{
		dialog.NewCommandItem(a.com.Styles, "toggle_action_detail", "Toggle action detail", shortcut, dialog.ActionToggleActionDetail{}),
	}
}

// HelpBindings implements helpFeature.
func (a *actionDetail) HelpBindings() []key.Binding {
	return []key.Binding{a.host.KeyMap().Chat.ToggleActionDetail}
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
