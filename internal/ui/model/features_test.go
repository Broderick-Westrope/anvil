package model

import (
	"testing"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/autocomplete"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	uistyles "github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

// fakeFeatureMsg, fakeFeatureAction and fakeObservedMsg belong to
// fakeFeature; no upstream case matches them.
type (
	fakeFeatureMsg    struct{}
	fakeFeatureAction struct{}
	fakeObservedMsg   struct{ title string }
)

// fakeFeature records what the routing offers it. It claims its own
// message and action types and the f9 key.
type fakeFeature struct {
	u *UI

	observed []tea.Msg
	msgs     []tea.Msg
	keys     []tea.KeyPressMsg
	actions  []dialog.Action
	entries  []*dialog.CommandItem
	tops     []*Chat
}

func (f *fakeFeature) DrillInChanged(top *Chat) tea.Cmd {
	f.tops = append(f.tops, top)
	return nil
}

var fakeFeatureKey = key.NewBinding(key.WithKeys("f9"))

func (f *fakeFeature) Observe(msg tea.Msg) tea.Cmd {
	f.observed = append(f.observed, msg)
	switch msg.(type) {
	case pubsub.Event[session.Session]:
		// The title UI shows before update applies the event.
		title := f.u.session.Title
		return func() tea.Msg { return fakeObservedMsg{title: title} }
	case tea.TerminalVersionMsg:
		return func() tea.Msg { return fakeObservedMsg{title: "early return"} }
	}
	return nil
}

func (f *fakeFeature) HandleMsg(msg tea.Msg) (tea.Cmd, bool) {
	f.msgs = append(f.msgs, msg)
	_, ok := msg.(fakeFeatureMsg)
	return nil, ok
}

func (f *fakeFeature) HandleKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	f.keys = append(f.keys, msg)
	return nil, key.Matches(msg, fakeFeatureKey)
}

func (f *fakeFeature) HandleAction(action dialog.Action) (tea.Cmd, bool) {
	f.actions = append(f.actions, action)
	_, ok := action.(fakeFeatureAction)
	return nil, ok
}

func (f *fakeFeature) PaletteEntries() []*dialog.CommandItem { return f.entries }

func newFeatureTestUI(t *testing.T) (*UI, *fakeFeature) {
	t.Helper()
	ws := newUITestWorkspace()
	u := newTestUI()
	u.com.Workspace = ws
	u.keyMap = DefaultKeyMap()
	u.dialog = dialog.NewOverlay()
	sty := u.com.Styles.Attachments
	renderer := attachments.NewRenderer(sty)
	u.attachments = attachments.New(renderer, attachments.Keymap{})
	u.slashAC = autocomplete.New(nil, 10)
	sess := ws.sessions["sess-1"]
	u.session = &sess
	f := &fakeFeature{u: u}
	u.features.register(f)
	u.updateLayoutAndSize()
	return u, f
}

func TestFeaturesObserveSharedMessagesBeforeUpdate(t *testing.T) {
	t.Parallel()

	u, f := newFeatureTestUI(t)
	renamed := *u.session
	renamed.Title = "Renamed"
	_, cmd := u.Update(pubsub.Event[session.Session]{Type: pubsub.UpdatedEvent, Payload: renamed})

	require.Equal(t, "Renamed", u.session.Title, "update still applies the event")
	require.Contains(t, cmdMsgs(cmd), tea.Msg(fakeObservedMsg{title: "Mine"}),
		"the feature sees the state before update and its command survives")
	require.Empty(t, f.msgs, "a message an upstream case handles is never offered to claim")
}

func TestFeaturesNeverSeeInputAsMessages(t *testing.T) {
	t.Parallel()

	tests := map[string]tea.Msg{
		"key":         tea.KeyPressMsg{Code: 'a', Text: "a"},
		"paste":       tea.PasteMsg{Content: "pasted"},
		"click":       tea.MouseClickMsg{X: 1, Y: 1},
		"key release": tea.KeyReleaseMsg{Code: 'a'},
		"paste start": tea.PasteStartMsg{},
		"wheel":       tea.MouseWheelMsg{},
	}
	for name, msg := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u, f := newFeatureTestUI(t)
			u.Update(msg)
			require.Empty(t, f.observed)
			require.Empty(t, f.msgs)
		})
	}
}

func TestFeatureClaimsItsOwnMessageBeforeTheDialog(t *testing.T) {
	t.Parallel()

	u, f := newFeatureTestUI(t)
	u.dialog.OpenDialog(&stubDialog{id: "stub", action: dialog.ActionClose{}})
	u.Update(fakeFeatureMsg{})

	require.Equal(t, []tea.Msg{fakeFeatureMsg{}}, f.msgs)
	require.True(t, u.dialog.ContainsDialog("stub"), "a claimed message never reaches the dialog")
}

func TestFeatureKeyIsOfferedWhenNoGlobalKeyMatches(t *testing.T) {
	t.Parallel()

	u, f := newFeatureTestUI(t)
	u.Update(tea.KeyPressMsg{Code: tea.KeyF9})

	require.Len(t, f.keys, 1)
	require.Empty(t, u.textarea.Value())
}

func TestFeatureKeyIsBlockedByAMatchingGlobalKeyWhoseConditionFails(t *testing.T) {
	t.Parallel()

	u, f := newFeatureTestUI(t)
	u.keyMap.Chat.TogglePills = key.NewBinding(key.WithKeys("f9"))
	u.session = nil
	u.Update(tea.KeyPressMsg{Code: tea.KeyF9})

	require.Empty(t, f.keys)
}

func TestFeatureClaimsItsDialogAction(t *testing.T) {
	t.Parallel()

	u, f := newFeatureTestUI(t)
	u.dialog.OpenDialog(&stubDialog{id: "stub", action: fakeFeatureAction{}})
	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.Equal(t, []dialog.Action{fakeFeatureAction{}}, f.actions)
	require.Empty(t, cmdMsgs(cmd), "a claimed action isn't sent back as a message")
}

func TestPaletteListsFeatureEntries(t *testing.T) {
	t.Parallel()

	u, f := newFeatureTestUI(t)
	f.entries = []*dialog.CommandItem{
		dialog.NewCommandItem(u.com.Styles, "fake_entry", "Zebra Fake Entry", "", fakeFeatureAction{}),
	}
	u.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	require.True(t, u.dialog.ContainsDialog(dialog.CommandsID))
	for _, r := range "zebra fake" {
		u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.Contains(t, f.actions, dialog.Action(fakeFeatureAction{}))
}

func TestObservedCommandsSurviveUpdatesEarlyReturns(t *testing.T) {
	t.Parallel()

	u, _ := newFeatureTestUI(t)
	_, cmd := u.Update(tea.TerminalVersionMsg{Name: "xterm"})
	require.Contains(t, cmdMsgs(cmd), tea.Msg(fakeObservedMsg{title: "early return"}))
}

func TestTheFirstFeatureToClaimWins(t *testing.T) {
	t.Parallel()

	u, first := newFeatureTestUI(t)
	second := &fakeFeature{u: u}
	u.features.register(second)
	u.Update(fakeFeatureMsg{})
	u.Update(tea.KeyPressMsg{Code: tea.KeyF9})
	u.dialog.OpenDialog(&stubDialog{id: "stub", action: fakeFeatureAction{}})
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.Len(t, first.msgs, 1)
	require.Len(t, first.keys, 1)
	require.Len(t, first.actions, 1)
	require.Empty(t, second.msgs)
	require.Empty(t, second.keys)
	require.Empty(t, second.actions)
	require.Len(t, second.observed, len(first.observed), "every feature observes")
}

func TestFeaturesIgnoreHighFrequencyMessagesWithoutAllocating(t *testing.T) {
	f := newUIFixture(t)
	f.u.features.register(newBranchSummaryFeature(uiHost{f.u}, f.u.com, f.ws))
	msgs := []tea.Msg{spinner.TickMsg{}, animTickMsg{}, tea.MouseMotionMsg{}}
	allocs := testing.AllocsPerRun(100, func() {
		for _, msg := range msgs {
			f.u.features.observe(msg)
			f.u.features.handleMsg(msg)
		}
	})
	require.Zero(t, allocs)
}

func BenchmarkFeaturesIgnoreHighFrequencyMessages(b *testing.B) {
	ws := newUITestWorkspace()
	u := newTestUI()
	u.com.Workspace = ws
	u.keyMap = DefaultKeyMap()
	u.dialog = dialog.NewOverlay()
	u.features.register(newBranchSummaryFeature(uiHost{u}, u.com, ws))
	msgs := []tea.Msg{spinner.TickMsg{}, animTickMsg{}, tea.MouseMotionMsg{}}
	b.ReportAllocs()
	for b.Loop() {
		for _, msg := range msgs {
			u.features.observe(msg)
			u.features.handleMsg(msg)
		}
	}
}

// guardFeature claims cancel keys and refuses navigation while armed.
type guardFeature struct {
	fakeFeature
	armed     bool
	cancelled int
}

type guardCancelledMsg struct{}

func (g *guardFeature) Cancel() (tea.Cmd, bool) {
	if !g.armed {
		return nil, false
	}
	g.cancelled++
	return func() tea.Msg { return guardCancelledMsg{} }, true
}

func (g *guardFeature) BlockNavigation() tea.Cmd {
	if !g.armed {
		return nil
	}
	return util.ReportWarn("guarded")
}

func newGuardTestUI(t *testing.T) (*UI, *guardFeature) {
	t.Helper()
	u, _ := newFeatureTestUI(t)
	g := &guardFeature{fakeFeature: fakeFeature{u: u}, armed: true}
	u.features.register(g)
	return u, g
}

func TestCancelFeatureClaimsTheCancelKeyFirst(t *testing.T) {
	t.Parallel()
	u, g := newGuardTestUI(t)
	u.focus = uiFocusEditor

	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})

	require.Equal(t, 1, g.cancelled)
	require.Contains(t, cmdMsgs(cmd), tea.Msg(guardCancelledMsg{}))
}

func TestNavigationGuardRefusesARewind(t *testing.T) {
	t.Parallel()
	u, _ := newGuardTestUI(t)

	cmd := u.handleNavigateTree(dialog.ActionNavigateTree{MessageID: "m"})

	require.Nil(t, u.branchNavigation, "nothing is snapshotted for a refused rewind")
	msgs := cmdMsgs(cmd)
	require.Len(t, msgs, 1)
	require.Equal(t, "guarded", msgs[0].(util.InfoMsg).Msg)
}

func TestNavigationGuardRefusesAReturnToPreBranch(t *testing.T) {
	t.Parallel()
	u, _ := newGuardTestUI(t)
	u.pendingBranch = &branchReturnSnapshot{sessionID: u.session.ID, leafID: "old"}

	cmd := u.beginBranchReturn(true)

	require.False(t, u.branchRestoring)
	msgs := cmdMsgs(cmd)
	require.Len(t, msgs, 1)
	require.Equal(t, "guarded", msgs[0].(util.InfoMsg).Msg)
}

func TestNavigationGuardHoldsMetadataEntries(t *testing.T) {
	t.Parallel()
	u, g := newGuardTestUI(t)

	u.session.LeafMessageID = "leaf"
	entry := message.ModelChangeContent{Provider: "p", ModelID: "m"}

	require.Nil(t, u.writeMetadataEntry(message.MessageTypeModelChange, entry),
		"a metadata entry would move the leaf")

	g.armed = false
	require.NotNil(t, u.writeMetadataEntry(message.MessageTypeModelChange, entry))
}

func TestFeaturesHearOfTheTopDrillInInTheUpdateThatChangesIt(t *testing.T) {
	t.Parallel()

	u, f := newFeatureTestUI(t)
	sty := uistyles.TokyoNight()
	item := chat.NewToolMessageItem(&sty, "msg-1", message.ToolCall{ID: "tc-1", Name: "bash", Input: `{"command":"ls"}`, Finished: true}, &message.ToolResult{ToolCallID: "tc-1", Content: "ok"}, false, chat.ToolItemOptions{})

	u.Update(util.ToolDrillInMsg{ToolItem: item, Label: "Bash"})
	require.Len(t, f.tops, 1)
	require.Same(t, u.drillStack[0].chat, f.tops[0])

	u.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	require.Len(t, f.tops, 1, "told only when the top changes")

	// Going back is a key, which features never observe.
	u.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.False(t, u.isDrilledIn())
	require.Len(t, f.tops, 2)
	require.Nil(t, f.tops[1])
}

// growingFooter is a drill-in footer whose height a test sets.
type growingFooter struct{ lines int }

func (g *growingFooter) Observe(tea.Msg) tea.Cmd                    { return nil }
func (g *growingFooter) HandleMsg(tea.Msg) (tea.Cmd, bool)          { return nil, false }
func (g *growingFooter) HandleKey(tea.KeyPressMsg) (tea.Cmd, bool)  { return nil, false }
func (g *growingFooter) HandleAction(dialog.Action) (tea.Cmd, bool) { return nil, false }
func (g *growingFooter) DrillInFooter() footerView                  { return fixedFooter(g.lines) }

type fixedFooter int

func (f fixedFooter) Lines() int        { return int(f) }
func (f fixedFooter) Render(int) string { return "" }

func TestFooterHeightIsTheOneLastLaidOut(t *testing.T) {
	t.Parallel()
	g := &growingFooter{lines: 4}
	var fs features
	fs.register(g)

	require.Zero(t, fs.drillInFooterLines(), "nothing laid out yet")
	fs.layoutFooter()
	require.Equal(t, 4, fs.drillInFooterLines())

	g.lines = 7
	require.Equal(t, 4, fs.drillInFooterLines(), "drawing keeps the laid-out height")
	fs.layoutFooter()
	require.Equal(t, 7, fs.drillInFooterLines())
}
