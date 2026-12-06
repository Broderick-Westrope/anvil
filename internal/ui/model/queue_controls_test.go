package model

import (
	"context"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
)

// fakeQueueWorkspace is an in-memory queue for one session.
type fakeQueueWorkspace struct {
	items      []agent.QueuedItem
	paused     bool
	dialogOpen bool
	endedEdits int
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
func (*fakeQueueWorkspace) AgentIsSessionBusy(string) bool             { return false }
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
