package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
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
}

func TestActionDetailSaysWhenNothingFolds(t *testing.T) {
	t.Parallel()

	f, host := newActionDetailTest(true)
	host.noFolds = true

	cmd, ok := f.HandleKey(tea.KeyPressMsg{Code: 'A', Text: "A"})

	require.True(t, ok)
	require.Equal(t, util.NewInfoMsg("No folded actions here"), cmd())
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
	f := newFoldFixture()
	u.chat.SetSize(100, 40)
	u.chat.SetMessages(f.finishedTurn("r")...)
	drill := newFoldChat(f, 100, 40, f.finishedTurn("d")...)
	u.drillStack = []drillInEntry{{chat: drill}}

	open, ok := uiHost{u}.ToggleAllFolds()

	require.True(t, open)
	require.True(t, ok)
	require.Contains(t, listIDs(drill), "dt1")
	require.NotContains(t, listIDs(u.chat), "rt1", "the root chat under the drill-in is left alone")
	u.focus = uiFocusMain
	require.True(t, uiHost{u}.ChatFocused())
	u.focus = uiFocusEditor
	require.False(t, uiHost{u}.ChatFocused())
}

func TestASummaryLineShowsItsFoldKeysInHelp(t *testing.T) {
	t.Parallel()

	m := newSplitTestUI()
	m.keyMap = DefaultKeyMap()
	m.attachments = attachments.New(attachments.NewRenderer(m.com.Styles.Attachments), attachments.Keymap{})
	m.state = uiChat
	m.session = &session.Session{ID: "s"}
	m.focus = uiFocusMain
	f := newFoldFixture()
	m.chat.SetSize(100, 40)
	m.chat.SetMessages(f.finishedTurn("x")...)

	m.chat.list.SetSelected(m.chat.indexInList(m.chat.fold.summaries["xu"]))
	require.IsType(t, &chat.TurnSummaryItem{}, m.chat.SelectedItem())
	require.Subset(t, helpTexts(m.ShortHelp()), []string{"space/enter expand/collapse", "A expand/collapse all"})

	m.chat.list.SetSelected(1)
	require.IsType(t, &chat.AssistantMessageItem{}, m.chat.SelectedItem())
	require.NotContains(t, helpTexts(m.ShortHelp()), "A expand/collapse all", "a reply has no fold keys")
}

func TestFullHelpListsAOnce(t *testing.T) {
	t.Parallel()

	m := newSplitTestUI()
	m.keyMap = DefaultKeyMap()
	m.attachments = attachments.New(attachments.NewRenderer(m.com.Styles.Attachments), attachments.Keymap{})
	m.features.register(newActionDetail(uiHost{m}, m.com))
	m.state = uiChat
	m.session = &session.Session{ID: "s"}
	m.focus = uiFocusMain
	f := newFoldFixture()
	m.chat.SetSize(100, 40)
	m.chat.SetMessages(f.finishedTurn("x")...)

	count := func() int {
		n := 0
		for _, group := range m.FullHelp() {
			for _, text := range helpTexts(group) {
				if text == "A expand/collapse all" {
					n++
				}
			}
		}
		return n
	}
	m.chat.list.SetSelected(1)
	require.Equal(t, 1, count(), "on a reply")
	m.chat.list.SetSelected(m.chat.indexInList(m.chat.fold.summaries["xu"]))
	require.Equal(t, 1, count(), "on a summary line")
}
