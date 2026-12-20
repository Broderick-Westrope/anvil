package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

func newActionDetailTest(focused bool) (*actionDetail, *fakeHost) {
	host := &fakeHost{overlay: dialog.NewOverlay(), keyMap: DefaultKeyMap(), chatFocused: focused}
	return newActionDetail(host, common.DefaultCommon(nil)), host
}

func TestActionDetailKeyTogglesEveryFoldInChatFocus(t *testing.T) {
	t.Parallel()

	f, host := newActionDetailTest(true)

	cmd, ok := f.HandleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})
	require.True(t, ok)
	require.Equal(t, util.NewInfoMsg("Expanded every turn's actions"), cmd())
	cmd, ok = f.HandleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})
	require.True(t, ok)
	require.Equal(t, util.NewInfoMsg("Folded every turn's actions"), cmd())

	require.Equal(t, 2, host.foldToggles)
	require.Equal(t, []string{"A"}, f.HelpBindings()[0].Keys())
}

func TestActionDetailKeyIsALetterInTheEditor(t *testing.T) {
	t.Parallel()

	f, host := newActionDetailTest(false)

	_, ok := f.HandleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})
	require.False(t, ok)
	require.Zero(t, host.foldToggles)

	host.chatFocused = true
	_, ok = f.HandleKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	require.False(t, ok, "only A")
	require.Zero(t, host.foldToggles)
}

func TestActionDetailPaletteEntryToggles(t *testing.T) {
	t.Parallel()

	f, host := newActionDetailTest(false)
	host.overlay.OpenDialog(&stubDialog{id: dialog.CommandsID})
	entries := f.PaletteEntries()
	require.Len(t, entries, 1)
	require.Equal(t, "toggle_action_detail", entries[0].ID())

	cmd, ok := f.HandleAction(entries[0].Action())

	require.True(t, ok)
	require.Equal(t, util.NewInfoMsg("Expanded every turn's actions"), cmd())
	require.Equal(t, 1, host.foldToggles)
	require.False(t, host.overlay.ContainsDialog(dialog.CommandsID))
	_, ok = f.HandleAction(dialog.ActionToggleCompactMode{})
	require.False(t, ok)
}

func TestUIHostTogglesFoldsInTheChatOnScreen(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	drill := NewChat(u.com)
	u.drillStack = []drillInEntry{{chat: drill}}

	require.True(t, uiHost{u}.ToggleAllFolds())

	require.True(t, drill.foldsOpen)
	require.False(t, u.chat.foldsOpen, "the root chat under the drill-in is left alone")
	u.focus = uiFocusMain
	require.True(t, uiHost{u}.ChatFocused())
	u.focus = uiFocusEditor
	require.False(t, uiHost{u}.ChatFocused())
}
