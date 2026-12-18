package model

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// fakeQueueWorkspace is an in-memory queue for one session.
type fakeQueueWorkspace struct {
	items      []agent.QueuedItem
	paused     bool
	dialogOpen bool
	endedEdits int
	busy       bool
}

func (w *fakeQueueWorkspace) AgentQueuedItems(string) []agent.QueuedItem { return w.items }

func (w *fakeQueueWorkspace) take(id string) (agent.QueuedInput, error) {
	for i, item := range w.items {
		if item.ID == id {
			w.items = append(w.items[:i:i], w.items[i+1:]...)
			return item.Input, nil
		}
	}
	return agent.QueuedInput{}, agent.ErrNotQueued
}

func (w *fakeQueueWorkspace) AgentRemoveQueued(_, id string) (agent.QueuedInput, error) {
	return w.take(id)
}

func (w *fakeQueueWorkspace) AgentEditQueued(_, id string) (agent.QueuedInput, error) {
	input, err := w.take(id)
	if err == nil {
		w.paused = true
	}
	return input, err
}

func (*fakeQueueWorkspace) AgentMoveQueued(string, string, int) error  { return nil }
func (w *fakeQueueWorkspace) AgentSetQueuePaused(_ string, p bool)     { w.paused = p }
func (w *fakeQueueWorkspace) AgentQueuePaused(string) bool             { return w.paused }
func (w *fakeQueueWorkspace) AgentIsSessionBusy(string) bool           { return w.busy }
func (w *fakeQueueWorkspace) AgentQueuedPromptsTotal() int             { return len(w.items) }
func (w *fakeQueueWorkspace) AgentClearQueue(string)                   { w.items, w.paused = nil, false }
func (w *fakeQueueWorkspace) AgentEndQueueEdit(string)                 { w.endedEdits++ }
func (w *fakeQueueWorkspace) AgentSetQueueDialogOpen(_ string, o bool) { w.dialogOpen = o }

// fakeQueueHost is a queueHost with a composer that records what lands
// in it.
type fakeQueueHost struct {
	fakeHost
	composer  *agent.QueuedInput
	submitted []agent.QueuedInput
	focused   bool
	// onSubmit runs as SubmitInput is called.
	onSubmit func()
	// reloading reports a reload in progress.
	reloading bool
}

func (h *fakeQueueHost) Reloading() bool { return h.reloading }

func (h *fakeQueueHost) ComposerHasDraft() bool { return h.composer != nil }

func (h *fakeQueueHost) LoadComposer(input agent.QueuedInput) tea.Cmd {
	h.composer = &input
	return nil
}

func (h *fakeQueueHost) TakeComposer() (agent.QueuedInput, bool) {
	if h.composer == nil || !h.focused {
		return agent.QueuedInput{}, false
	}
	input := *h.composer
	h.composer = nil
	return input, true
}

func (h *fakeQueueHost) SubmitInput(input agent.QueuedInput) (tea.Cmd, bool) {
	if h.onSubmit != nil {
		h.onSubmit()
	}
	h.submitted = append(h.submitted, input)
	return nil, input.Text != "quit"
}

func newTestQueueControls(items ...string) (*queueControls, *fakeQueueHost, *fakeQueueWorkspace) {
	host := &fakeQueueHost{fakeHost: fakeHost{session: &session.Session{ID: "s"}, overlay: dialog.NewOverlay()}}
	ws := &fakeQueueWorkspace{}
	for i, text := range items {
		ws.items = append(ws.items, agent.QueuedItem{ID: string(rune('a' + i)), Input: agent.QueuedInput{Text: text}})
	}
	return newQueueControls(host, common.DefaultCommon(nil), ws), host, ws
}

func openQueue(t *testing.T, q *queueControls) {
	t.Helper()
	_, ok := q.HandleAction(actionOpenQueue{})
	require.True(t, ok)
	require.True(t, q.host.Dialogs().ContainsDialog(dialog.QueueID))
}

func TestQueueDialogHoldsTheQueueWhileOpen(t *testing.T) {
	t.Parallel()

	q, _, ws := newTestQueueControls("one")
	openQueue(t, q)
	require.True(t, ws.dialogOpen)
	_, ok := q.HandleAction(dialog.ActionQueueClose{})
	require.True(t, ok)
	require.False(t, ws.dialogOpen)
	require.False(t, q.host.Dialogs().ContainsDialog(dialog.QueueID))
}

func TestQueueDialogClosedElsewhereReleasesItsHold(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls("one")
	openQueue(t, q)
	host.overlay.CloseDialog(dialog.QueueID)
	q.Observe(nil)
	require.False(t, ws.dialogOpen)
}

func TestEditingPullsAQueuedPromptIntoTheComposer(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls("one", "two")
	openQueue(t, q)
	_, ok := q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{ID: "b"}})
	require.True(t, ok)
	require.Equal(t, &agent.QueuedInput{Text: "two"}, host.composer)
	require.True(t, ws.paused)
	require.False(t, ws.dialogOpen, "the dialog closes")
	require.Len(t, ws.items, 1)
	require.True(t, q.TakeEdit("s"), "the composer holds the edit")
}

func TestEditingIsRefusedOverADraft(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls("one")
	host.composer = &agent.QueuedInput{Text: "draft"}
	openQueue(t, q)
	cmd, ok := q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{ID: "a"}})
	require.True(t, ok)
	require.NotNil(t, cmd, "a notice explains")
	require.Equal(t, "draft", host.composer.Text)
	require.Len(t, ws.items, 1)
	require.False(t, ws.paused)
	require.True(t, ws.dialogOpen)
}

func TestClearingTheComposerEndsTheEdit(t *testing.T) {
	t.Parallel()

	q, _, ws := newTestQueueControls("one")
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{ID: "a"}})
	q.ComposerChanged("s", true)
	require.Zero(t, ws.endedEdits)
	q.ComposerChanged("s", false)
	require.Equal(t, 1, ws.endedEdits)
	q.ComposerChanged("s", false)
	require.Equal(t, 1, ws.endedEdits, "once")
}

func TestSendingTheEditTakesItSoClearingDoesntEndItAgain(t *testing.T) {
	t.Parallel()

	q, _, ws := newTestQueueControls("one")
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{ID: "a"}})
	require.True(t, q.TakeEdit("s"))
	q.ComposerChanged("s", false)
	require.Zero(t, ws.endedEdits, "the send ends the edit in admission")
}

func TestParkingAndSendingParkedItems(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls("one")
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueuePark{ID: "a"})
	require.Empty(t, ws.items)
	require.Equal(t, []agent.QueuedInput{{Text: "one"}}, q.Parked("s"))

	q.HandleAction(dialog.ActionQueueSendParked{Index: 0})
	require.Equal(t, []agent.QueuedInput{{Text: "one"}}, host.submitted)
	require.Empty(t, q.Parked("s"))
}

func TestParkingFromTheComposer(t *testing.T) {
	t.Parallel()

	q, host, _ := newTestQueueControls()
	host.composer = &agent.QueuedInput{Text: "later"}
	host.focused = true
	_, ok := q.HandleKey(tea.KeyPressMsg{Code: 'p', Mod: tea.ModAlt})
	require.True(t, ok)
	require.Nil(t, host.composer)
	require.Equal(t, []agent.QueuedInput{{Text: "later"}}, q.Parked("s"))
	require.Len(t, q.PaletteEntries(), 1, "parked items alone offer the dialog")
}

func TestEditingAParkedItemLeavesTheQueueRunning(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls()
	q.parked["s"] = []agent.QueuedInput{{Text: "later"}}
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{Parked: true}})
	require.Equal(t, "later", host.composer.Text)
	require.False(t, ws.paused)
	require.Empty(t, q.Parked("s"))
	require.False(t, q.TakeEdit("s"))
}

func TestQueueControlsHideWhileDrilledIn(t *testing.T) {
	t.Parallel()

	q, host, _ := newTestQueueControls("one")
	require.NotEmpty(t, q.PaletteEntries())
	host.viewedChild = "child"
	require.Empty(t, q.PaletteEntries())
	_, ok := q.HandleKey(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	require.False(t, ok)
}

func TestActingOnAStartedPromptReportsIt(t *testing.T) {
	t.Parallel()

	q, _, _ := newTestQueueControls("one")
	openQueue(t, q)
	cmd, _ := q.HandleAction(dialog.ActionQueueDelete{Ref: dialog.QueueRef{ID: "gone"}})
	require.NotNil(t, cmd)
	cmd, _ = q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{ID: "gone"}})
	require.NotNil(t, cmd)
}

func TestQueueLossText(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		queued, parked int
		want           string
	}{
		"nothing":      {want: ""},
		"one queued":   {queued: 1, want: "1 queued prompt will be lost."},
		"both, plural": {queued: 2, parked: 3, want: "2 queued prompts and 3 parked items will be lost."},
		"parked only":  {parked: 1, want: "1 parked item will be lost."},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, queueLossText(tc.queued, tc.parked))
		})
	}
}

func newQueueUIFixture(t *testing.T, texts ...string) *uiFixture {
	t.Helper()
	f := newUIFixture(t)
	f.ws.queuedList = map[string][]agent.QueuedItem{}
	f.ws.paused = map[string]bool{}
	f.ws.dialogOpen = map[string]bool{}
	f.ws.queued = map[string]int{}
	for i, text := range texts {
		f.ws.queuedList["sess-1"] = append(f.ws.queuedList["sess-1"], agent.QueuedItem{ID: string(rune('a' + i)), Input: agent.QueuedInput{Text: text}})
	}
	f.ws.queued["sess-1"] = len(texts)
	f.u.queue = newQueueControls(uiHost{f.u}, f.u.com, f.ws)
	f.u.features.register(f.u.queue)
	return f
}

func TestEditingAQueuedPromptThenSendingItEndsTheEditInTheSend(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one")
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	require.True(t, f.u.dialog.ContainsDialog(dialog.QueueID))
	require.True(t, f.ws.dialogOpen["sess-1"])

	f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, f.u.dialog.ContainsDialog(dialog.QueueID))
	require.False(t, f.ws.dialogOpen["sess-1"])
	require.Equal(t, "one", f.u.textarea.Value())

	for _, k := range typeKeys(" fixed") {
		f.press(k)
	}
	f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, []agent.QueuedInput{{Text: "one fixed", EndsEdit: true}}, f.ws.inputs)
	require.Empty(t, f.ws.endedEdits, "the send ends the edit, not the UI")
}

func TestClearingAnEditedPromptEndsTheEdit(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one")
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, "one", f.u.textarea.Value())
	for range len("one") {
		f.press(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	require.Equal(t, []string{"sess-1"}, f.ws.endedEdits)
}

func TestParkingFromTheComposerKeepsTheDraftOutOfTheQueue(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t)
	for _, k := range typeKeys("later") {
		f.press(k)
	}
	f.press(tea.KeyPressMsg{Code: 'p', Mod: tea.ModAlt})
	require.Empty(t, f.u.textarea.Value())
	require.Empty(t, f.ws.runs)
	require.Equal(t, []agent.QueuedInput{{Text: "later"}}, f.u.queue.Parked("sess-1"))
}

func TestAnEditedSlashCommandCarriesTheEditsEndIntoItsSend(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "/demo old")
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, "/demo old", f.u.textarea.Value())

	f.submit("/demo new")
	require.Len(t, f.ws.inputs, 1)
	require.Equal(t, agent.QueuedInput{Text: "/demo new", EndsEdit: true}, f.ws.inputs[0])
	require.Empty(t, f.ws.endedEdits)
}

// A builtin command sends no prompt, so the UI ends the edit itself.
func TestAnEditedPromptThatNeverReachesTheQueueEndsTheEdit(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one")
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
	f.submit("/tree")
	require.Empty(t, f.ws.inputs)
	require.Equal(t, []string{"sess-1"}, f.ws.endedEdits)
}

func TestSendingAParkedItemClosesTheDialogFirst(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls()
	q.parked["s"] = []agent.QueuedInput{{Text: "later"}}
	openQueue(t, q)
	host.onSubmit = func() { require.False(t, ws.dialogOpen, "the send isn't held by the dialog") }
	q.HandleAction(dialog.ActionQueueSendParked{Index: 0})
	require.Len(t, host.submitted, 1)
	require.False(t, host.overlay.ContainsDialog(dialog.QueueID))
}

func TestDeletingASessionDropsItsParkedItems(t *testing.T) {
	t.Parallel()

	q, _, _ := newTestQueueControls()
	q.parked["gone"] = []agent.QueuedInput{{Text: "later"}}
	q.Observe(pubsub.Event[session.Session]{Type: pubsub.DeletedEvent, Payload: session.Session{ID: "gone"}})
	require.Zero(t, q.ParkedCount())
}

func TestADialogClosedByAKeyReleasesItsHoldInTheSameUpdate(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one")
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	require.True(t, f.ws.dialogOpen["sess-1"])
	f.u.dialog.CloseFrontDialog()
	f.press(tea.KeyPressMsg{Code: 'x'})
	require.False(t, f.ws.dialogOpen["sess-1"])
}

func (*uiTestWorkspace) GetAllSessionMessages(context.Context, string) ([]message.Message, error) {
	return nil, nil
}

// The composer is shared, so an edit's text that moves with the user to
// another session is no longer that session's edit.
func TestSwitchingSessionEndsTheEdit(t *testing.T) {
	t.Parallel()

	q, _, ws := newTestQueueControls("one")
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{ID: "a"}})
	q.ComposerChanged("other", true)
	require.Equal(t, 1, ws.endedEdits)
	require.False(t, q.Editing("other"))
	require.False(t, q.Editing("s"))
}

func TestSendingAParkedQuitKeepsItParked(t *testing.T) {
	t.Parallel()

	q, _, _ := newTestQueueControls()
	q.parked["s"] = []agent.QueuedInput{{Text: "quit"}}
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueSendParked{Index: 0})
	require.Equal(t, []agent.QueuedInput{{Text: "quit"}}, q.Parked("s"))
}

func TestEscArmsCancelWithoutClearingTheQueue(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one")
	f.ws.busy = map[string]bool{"sess-1": true}
	f.u.cancelAgent()
	require.True(t, f.u.isCanceling)
	require.Empty(t, f.ws.clearedQueues)
	f.u.cancelAgent()
	require.Equal(t, []string{"sess-1"}, f.ws.cancelled)
	require.Empty(t, f.ws.clearedQueues)
}

func TestClearingFromTheDialogClearsTheQueue(t *testing.T) {
	t.Parallel()

	q, _, ws := newTestQueueControls("one", "two")
	openQueue(t, q)
	_, ok := q.HandleAction(dialog.ActionQueueClear{})
	require.True(t, ok)
	require.Empty(t, ws.items)
	require.False(t, ws.paused)
}

func TestQueuePaletteEntriesNeedQueuedPrompts(t *testing.T) {
	t.Parallel()

	q, _, ws := newTestQueueControls("one")
	var titles []string
	for _, item := range q.PaletteEntries() {
		titles = append(titles, item.ID())
	}
	require.Equal(t, []string{"edit_queue", "pause_queue", "clear_queue"}, titles)

	ws.items = nil
	q.parked["s"] = []agent.QueuedInput{{Text: "later"}}
	require.Len(t, q.PaletteEntries(), 1, "parked items alone offer only the dialog")
}

func TestThePillCountFollowsADialogActionInTheSameUpdate(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one", "two")
	f.press(tea.KeyPressMsg{Code: 'x'})
	require.Equal(t, 2, f.u.promptQueue)
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, 1, f.u.promptQueue)
}

func TestTheDialogClosesOnceItHasNothingToShow(t *testing.T) {
	t.Parallel()

	q, host, _ := newTestQueueControls("one")
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueDelete{Ref: dialog.QueueRef{ID: "a"}})
	require.False(t, host.overlay.ContainsDialog(dialog.QueueID))
}

func TestAWhitespaceDraftIsNotParked(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t)
	f.press(tea.KeyPressMsg{Code: ' ', Text: " "})
	f.press(tea.KeyPressMsg{Code: 'p', Mod: tea.ModAlt})
	require.Empty(t, f.u.queue.Parked("sess-1"))
}

// Clearing an edited draft ends the edit, and the pill reads the pause it
// lifted in the same update, not on the next message.
func TestThePillSeesAnEditEndedInTheSameUpdate(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one", "two")
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, f.u.queuePaused)
	f.ws.onEndEdit = func(id string) { f.ws.paused[id] = false }
	for range len("one") {
		f.press(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	require.False(t, f.u.queuePaused)
}

func TestThePalettesClearAsksInTheDialog(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls("one")
	_, ok := q.HandleAction(actionClearQueue{})
	require.True(t, ok)
	require.Len(t, ws.items, 1, "nothing is cleared before the answer")
	d, isQueue := host.overlay.Dialog(dialog.QueueID).(*dialog.Queue)
	require.True(t, isQueue)
	require.Equal(t, dialog.ActionQueueClear{}, d.HandleMsg(tea.KeyPressMsg{Code: 'y', Text: "y"}))
}

func TestThePaletteResumesAPausedQueue(t *testing.T) {
	t.Parallel()

	q, _, ws := newTestQueueControls("one")
	ws.paused = true
	var resume *dialog.CommandItem
	for _, item := range q.PaletteEntries() {
		if item.ID() == "resume_queue" {
			resume = item
		}
	}
	require.NotNil(t, resume)
	q.HandleAction(actionSetQueuePaused{paused: false})
	require.False(t, ws.paused)
}

func TestAParkedItemIsNotSentDuringAReload(t *testing.T) {
	t.Parallel()

	q, host, _ := newTestQueueControls()
	q.parked["s"] = []agent.QueuedInput{{Text: "later"}}
	host.reloading = true
	openQueue(t, q)
	cmd, _ := q.HandleAction(dialog.ActionQueueSendParked{Index: 0})
	require.NotNil(t, cmd)
	require.Empty(t, host.submitted)
	require.Len(t, q.Parked("s"), 1)
}

func TestCancellingWithPromptsQueuedSaysTheyArePaused(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one", "two")
	f.ws.busy = map[string]bool{"sess-1": true}
	f.u.cancelAgent()
	infos := f.run(f.u.cancelAgent())
	require.Len(t, infos, 1)
	require.Contains(t, infos[0].Msg, "2 queued prompts paused")
}

func TestARunFailureNamesItsSession(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	infos := f.run(f.u.handleAgentNotification(notify.Notification{Type: notify.TypeRunFailed, SessionTitle: "Mine", Error: "provider error"}))
	require.Len(t, infos, 1)
	require.Equal(t, "Mine: provider error", infos[0].Msg)
}

func TestAPromptNobodyViewsIsReportedInEveryWindow(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	infos := f.run(f.u.handleAgentNotification(notify.Notification{Type: notify.TypePermissionWaiting, SessionTitle: "Other", Detail: "bash"}))
	require.Len(t, infos, 1)
	require.Equal(t, `Other: "bash" is waiting for permission`, infos[0].Msg)
}

func TestTheQueuePillCheckNeedsNoSession(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	require.False(t, u.hasQueuePill())
}

func TestASecondEditEndsTheFirst(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls("one", "two")
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{ID: "a"}})
	host.composer = nil
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueEdit{Ref: dialog.QueueRef{ID: "b"}})
	require.Equal(t, 1, ws.endedEdits, "the first edit ended before the second began")
}

func TestADraftThatCantBeSentIsNotParked(t *testing.T) {
	t.Parallel()

	q, host, _ := newTestQueueControls()
	host.focused = true
	host.composer = &agent.QueuedInput{Skills: []string{"go-style"}}
	cmd, ok := q.HandleKey(tea.KeyPressMsg{Code: 'p', Mod: tea.ModAlt})
	require.True(t, ok)
	require.NotNil(t, cmd)
	require.Empty(t, q.Parked("s"))
	require.NotNil(t, host.composer, "the draft stays")
}

func TestCtrlCCancellingWithPromptsQueuedSaysTheyArePaused(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one")
	f.ws.busy = map[string]bool{"sess-1": true}
	f.ws.anyBusy = true
	infos := f.press(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	require.Contains(t, f.ws.cancelled, "sess-1")
	require.NotEmpty(t, infos)
	require.Contains(t, infos[len(infos)-1].Msg, "1 queued prompt paused")
}

// drawDialog renders d on a screen big enough to hold it, as plain text.
func drawDialog(d dialog.Dialog) string {
	scr := uv.NewScreenBuffer(200, 50)
	d.Draw(scr, scr.Bounds())
	return ansi.Strip(scr.Render())
}

func TestReportNotQueued(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		want string
	}{
		"no error":   {},
		"not queued": {err: fmt.Errorf("move: %w", agent.ErrNotQueued), want: noLongerQueuedMsg},
		"other":      {err: errors.New("boom"), want: "edit queue: boom"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := reportNotQueued(tc.err)
			if tc.want == "" {
				require.Nil(t, cmd)
				return
			}
			msgs := cmdMsgs(cmd)
			require.Len(t, msgs, 1)
			info, ok := msgs[0].(util.InfoMsg)
			require.True(t, ok)
			require.Equal(t, tc.want, info.Msg)
		})
	}
}

func TestParkedCountAddsUpEverySession(t *testing.T) {
	t.Parallel()

	q, _, _ := newTestQueueControls()
	q.parked["s"] = []agent.QueuedInput{{Text: "one"}, {Text: "two"}}
	q.parked["other"] = []agent.QueuedInput{{Text: "three"}}
	require.Equal(t, 3, q.ParkedCount())

	var none *queueControls
	require.Zero(t, none.ParkedCount())
}

func TestQueueLossWarningCountsQueuedAndParked(t *testing.T) {
	t.Parallel()

	q, _, _ := newTestQueueControls("one")
	q.parked["other"] = []agent.QueuedInput{{Text: "later"}}
	require.Equal(t, "1 queued prompt and 1 parked item will be lost.", q.QueueLossWarning())

	var none *queueControls
	require.Empty(t, none.QueueLossWarning())
}

func TestRestoringParkedItemsSkipsEmptySessions(t *testing.T) {
	t.Parallel()

	q, host, _ := newTestQueueControls()
	q.parked["stale"] = []agent.QueuedInput{{Text: "old"}}
	q.RestoreParked(map[string][]agent.QueuedInput{
		"s":     {{Text: "later"}},
		"empty": {},
	})
	require.Equal(t, map[string][]agent.QueuedInput{"s": {{Text: "later"}}}, q.AllParked())
	require.Equal(t, 1, host.relayouts)
}

func TestOnlyADeletedSessionLosesItsParkedItems(t *testing.T) {
	t.Parallel()

	q, _, _ := newTestQueueControls()
	q.parked["s"] = []agent.QueuedInput{{Text: "later"}}
	q.Observe(pubsub.Event[session.Session]{Type: pubsub.UpdatedEvent, Payload: session.Session{ID: "s"}})
	require.Equal(t, []agent.QueuedInput{{Text: "later"}}, q.Parked("s"))
}

func TestAnOpenDialogShowsPromptsThatArriveWhileOpen(t *testing.T) {
	t.Parallel()

	q, host, ws := newTestQueueControls("one")
	openQueue(t, q)
	ws.items = append(ws.items, agent.QueuedItem{ID: "b", Input: agent.QueuedInput{Text: "arrived"}})
	q.Observe(nil)
	require.Contains(t, drawDialog(host.overlay.Dialog(dialog.QueueID)), "arrived")
}

func TestSendingAParkedItemThatIsGoneDoesNothing(t *testing.T) {
	t.Parallel()

	tests := map[string]int{
		"before the first": -1,
		"past the last":    1,
	}
	for name, index := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			q, host, _ := newTestQueueControls()
			q.parked["s"] = []agent.QueuedInput{{Text: "later"}}
			openQueue(t, q)
			cmd, ok := q.HandleAction(dialog.ActionQueueSendParked{Index: index})
			require.True(t, ok)
			require.Nil(t, cmd)
			require.Empty(t, host.submitted)
			require.Equal(t, []agent.QueuedInput{{Text: "later"}}, q.Parked("s"))
		})
	}
}

func TestDeletingParkedItemsOneAtATime(t *testing.T) {
	t.Parallel()

	q, host, _ := newTestQueueControls()
	q.parked["s"] = []agent.QueuedInput{{Text: "first"}, {Text: "second"}}
	openQueue(t, q)
	q.HandleAction(dialog.ActionQueueDelete{Ref: dialog.QueueRef{Parked: true, Index: 0}})
	require.Equal(t, []agent.QueuedInput{{Text: "second"}}, q.Parked("s"))
	require.True(t, host.overlay.ContainsDialog(dialog.QueueID))

	q.HandleAction(dialog.ActionQueueDelete{Ref: dialog.QueueRef{Parked: true, Index: 0}})
	require.Empty(t, q.AllParked(), "the session's entry goes with its last item")
}

func TestTheDialogHoldsOnlyAnIdleUnpausedQueue(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		items        []string
		paused, busy bool
		want         bool
	}{
		"idle with prompts": {items: []string{"one"}, want: true},
		"nothing queued":    {},
		"paused":            {items: []string{"one"}, paused: true},
		"busy":              {items: []string{"one"}, busy: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			q, _, ws := newTestQueueControls(tc.items...)
			ws.paused, ws.busy = tc.paused, tc.busy
			require.Equal(t, tc.want, q.view("s").HeldByDialog)
		})
	}
}

func TestTakingTheComposerNeedsAFocusedDraft(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		focus uiFocusState
		draft string
		want  bool
	}{
		"focused draft":  {focus: uiFocusEditor, draft: "later", want: true},
		"chat focused":   {focus: uiFocusMain, draft: "later"},
		"empty composer": {focus: uiFocusEditor},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newUIFixture(t)
			f.u.focus = tc.focus
			f.u.setEditorText(tc.draft)
			input, ok := uiHost{f.u}.TakeComposer()
			require.Equal(t, tc.want, ok)
			if tc.want {
				require.Equal(t, agent.QueuedInput{Text: tc.draft}, input)
				require.Empty(t, f.u.textarea.Value())
				return
			}
			require.Zero(t, input)
			require.Equal(t, tc.draft, f.u.textarea.Value(), "the draft stays")
		})
	}
}

func newSkillUIFixture(t *testing.T) *uiFixture {
	t.Helper()
	f := newUIFixture(t)
	f.u.com.Workspace = &composerSkillWorkspace{Workspace: f.ws, active: map[string]*skills.Skill{
		"go-style": {Name: "go-style", Instructions: "use gofmt"},
		"tests":    {Name: "tests", Instructions: "write tests"},
	}}
	return f
}

func TestLoadingTheComposerDropsSkillsNoLongerActive(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		skills    []string
		wantChips []string
		wantInfo  string
	}{
		"all active": {skills: []string{"go-style"}, wantChips: []string{"go-style"}},
		"some gone": {
			skills:    []string{"gone", "go-style", "old", "tests"},
			wantChips: []string{"go-style", "tests"},
			wantInfo:  "Dropped skills that are no longer active: gone, old",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSkillUIFixture(t)
			cmd := uiHost{f.u}.LoadComposer(agent.QueuedInput{Text: "later", Skills: tc.skills})
			require.Equal(t, "later", f.u.textarea.Value())
			require.Equal(t, tc.wantChips, skillNames(f.u.attachments.SkillList()))
			if tc.wantInfo == "" {
				require.Nil(t, cmd)
				return
			}
			infos := f.run(cmd)
			require.Len(t, infos, 1)
			require.Equal(t, tc.wantInfo, infos[0].Msg)
		})
	}
}

func TestSendingAParkedItemPutsItsSkillsBeforeItsText(t *testing.T) {
	t.Parallel()

	f := newSkillUIFixture(t)
	cmd, consumed := uiHost{f.u}.SubmitInput(agent.QueuedInput{Text: "hello", Skills: []string{"go-style", "tests"}})
	require.True(t, consumed)
	f.run(cmd)
	want := skills.FormatContentXML("go-style", "use gofmt") + "\n\n" +
		skills.FormatContentXML("tests", "write tests") + "\n\nhello"
	require.Equal(t, []string{want}, f.ws.runs)
}

func TestSendingWithoutASessionStartsOne(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t)
	f.u.session = nil
	f.submit("hello")
	require.Equal(t, []string{"hello"}, f.ws.runs)
	require.Equal(t, []agent.QueuedInput{{Text: "hello"}}, f.ws.inputs)
}

// A parked item sent while the composer holds an edit isn't that edit: the
// edit stays open for the composer's own send.
func TestSendingAParkedItemDuringAnEditLeavesTheEditOpen(t *testing.T) {
	t.Parallel()

	f := newQueueUIFixture(t, "one")
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, "one", f.u.textarea.Value())
	f.u.queue.parked["sess-1"] = []agent.QueuedInput{{Text: "later"}}
	f.press(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	require.True(t, f.u.dialog.ContainsDialog(dialog.QueueID))

	f.dialogAction(dialog.ActionQueueSendParked{Index: 0})
	require.Equal(t, []agent.QueuedInput{{Text: "later"}}, f.ws.inputs)
	require.True(t, f.u.queue.Editing("sess-1"))
}

func TestSendingToABusySessionMentionsOnlyAPausedQueue(t *testing.T) {
	t.Parallel()

	const notice = "Queued behind the paused queue; resume it with alt+q"
	tests := map[string]struct {
		paused bool
		want   bool
	}{
		"paused":  {paused: true, want: true},
		"running": {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newQueueUIFixture(t)
			f.ws.busy = map[string]bool{"sess-1": true}
			f.ws.paused["sess-1"] = tc.paused
			f.u.queuePaused = tc.paused
			var msgs []string
			for _, info := range f.submit("hello") {
				msgs = append(msgs, info.Msg)
			}
			require.Equal(t, tc.want, slices.Contains(msgs, notice), "messages: %v", msgs)
		})
	}
}

func TestPillLeftHelpNeedsOpenPillsWithTodosAndAQueue(t *testing.T) {
	t.Parallel()

	todos := []session.Todo{{Content: "a", Status: session.TodoStatusPending}}
	tests := map[string]struct {
		expanded bool
		todos    []session.Todo
		want     bool
	}{
		"open with todos": {expanded: true, todos: todos, want: true},
		"closed":          {todos: todos},
		"no todos":        {expanded: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newQueueUIFixture(t, "one")
			f.u.focus = uiFocusMain
			f.u.session.Todos = tc.todos
			f.u.promptQueue = 1
			f.u.pillsExpanded = tc.expanded
			pillLeft := f.u.keyMap.Chat.PillLeft.Help()
			isPillLeft := func(b key.Binding) bool { return b.Help() == pillLeft }
			require.Equal(t, tc.want, slices.ContainsFunc(f.u.ShortHelp(), isPillLeft), "short help")
			require.Equal(t, tc.want, slices.ContainsFunc(slices.Concat(f.u.FullHelp()...), isPillLeft), "full help")
		})
	}
}
