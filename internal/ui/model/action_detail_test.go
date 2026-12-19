package model

import (
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

// expandActionsWorkspace records SetExpandActions calls.
type expandActionsWorkspace struct {
	set []bool
	err error
}

func (w *expandActionsWorkspace) SetExpandActions(scope config.Scope, on bool) error {
	if scope != config.ScopeGlobal {
		return errors.New("wrong scope")
	}
	w.set = append(w.set, on)
	return w.err
}

func newActionDetailTest(focused bool) (*actionDetail, *fakeHost, *expandActionsWorkspace) {
	host := &fakeHost{overlay: dialog.NewOverlay(), keyMap: DefaultKeyMap(), chatFocused: focused}
	ws := &expandActionsWorkspace{}
	return newActionDetail(host, common.DefaultCommon(nil), ws), host, ws
}

func TestActionDetailKeyTogglesAndPersistsInChatFocus(t *testing.T) {
	t.Parallel()

	f, host, ws := newActionDetailTest(true)

	cmd, ok := f.HandleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})
	require.True(t, ok)
	require.Equal(t, util.NewInfoMsg("Showing every turn's actions"), cmd())
	_, ok = f.HandleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})
	require.True(t, ok)

	require.Equal(t, []bool{true, false}, host.expandActions, "every chat re-lays out")
	require.Equal(t, []bool{true, false}, ws.set, "the setting persists")
}

func TestActionDetailKeyIsALetterInTheEditor(t *testing.T) {
	t.Parallel()

	f, host, ws := newActionDetailTest(false)

	_, ok := f.HandleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})
	require.False(t, ok)
	require.Empty(t, host.expandActions)
	require.Empty(t, ws.set)

	f.host.(*fakeHost).chatFocused = true
	_, ok = f.HandleKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	require.False(t, ok, "only A")
}

func TestActionDetailPaletteEntryToggles(t *testing.T) {
	t.Parallel()

	f, host, ws := newActionDetailTest(false)
	host.overlay.OpenDialog(&stubDialog{id: dialog.CommandsID})
	entries := f.PaletteEntries()
	require.Len(t, entries, 1)
	require.Equal(t, "toggle_action_detail", entries[0].ID())

	cmd, ok := f.HandleAction(entries[0].Action())

	require.True(t, ok)
	require.NotNil(t, cmd)
	require.Equal(t, []bool{true}, ws.set)
	require.Equal(t, []bool{true}, host.expandActions)
	require.False(t, host.overlay.ContainsDialog(dialog.CommandsID))
	_, ok = f.HandleAction(dialog.ActionToggleCompactMode{})
	require.False(t, ok)
}

func TestActionDetailReportsAFailedWrite(t *testing.T) {
	t.Parallel()

	f, _, ws := newActionDetailTest(true)
	ws.err = errors.New("read-only")

	cmd, _ := f.HandleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})

	msg, ok := cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeError, msg.Type)
	require.Equal(t, []string{"A"}, f.HelpBindings()[0].Keys())
}

func TestUIHostSetsExpandActionsOnEveryChat(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	drill := NewChat(u.com)
	u.drillStack = []drillInEntry{{chat: drill}}

	uiHost{u}.SetExpandActions(true)

	require.True(t, u.chat.ExpandActions())
	require.True(t, drill.ExpandActions())
	u.focus = uiFocusMain
	require.True(t, uiHost{u}.ChatFocused())
	u.focus = uiFocusEditor
	require.False(t, uiHost{u}.ChatFocused())
}
