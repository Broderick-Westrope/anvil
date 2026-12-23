package model

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// queueWorkspace is what the queue controls need from the workspace.
type queueWorkspace interface {
	AgentQueuedItems(sessionID string) []agent.QueuedItem
	AgentRemoveQueued(sessionID, itemID string) (agent.QueuedInput, error)
	AgentEditQueued(sessionID, itemID string) (agent.QueuedInput, error)
	AgentMoveQueued(sessionID, itemID string, delta int) error
	AgentSetQueuePaused(sessionID string, paused bool)
	AgentQueuePaused(sessionID string) bool
	AgentEndQueueEdit(sessionID string)
	AgentSetQueueDialogOpen(sessionID string, open bool)
	AgentClearQueue(sessionID string)
	AgentQueuedPromptsTotal() int
	AgentIsSessionBusy(sessionID string) bool
}

// queueHost is what the queue controls ask of UI besides featureHost: the
// composer they pull edited items into and park drafts from, and the
// submit path parked items are sent through.
type queueHost interface {
	featureHost
	// ComposerHasDraft reports whether the main composer holds text,
	// attachments or skill chips.
	ComposerHasDraft() bool
	// LoadComposer puts input in the empty main composer, dropping skill
	// chips whose skill is no longer active; the command reports those.
	LoadComposer(input agent.QueuedInput) tea.Cmd
	// TakeComposer empties the main composer and returns what it held,
	// or false when it's empty or not focused.
	TakeComposer() (agent.QueuedInput, bool)
	// Reloading reports whether /reload-instance is under way, when sends
	// are frozen into the composer.
	Reloading() bool
	// SubmitInput sends input to the root session as if typed in the
	// composer: it runs, queues, or runs as a command. It reports false
	// when input was a quit or reload, which consumes nothing.
	SubmitInput(input agent.QueuedInput) (tea.Cmd, bool)
}

// actionOpenQueue opens the queue dialog from the command palette.
type actionOpenQueue struct{}

// actionClearQueue asks, in the queue dialog, before clearing the queue
// from the command palette.
type actionClearQueue struct{}

// actionSetQueuePaused pauses or resumes the queue from the palette.
type actionSetQueuePaused struct{ paused bool }

const noLongerQueuedMsg = "That prompt is no longer queued"

// queueControls lets the user edit, delete, reorder and pause the root
// session's queued prompts from the queue dialog, and keeps the parked
// items: prompts to send later, which never queue until sent. The methods
// UI calls on every update accept a nil *queueControls, which has nothing
// queued or parked, as in the UIs that tests build by hand.
type queueControls struct {
	host queueHost
	com  *common.Common
	ws   queueWorkspace
	keys struct{ Open, Park key.Binding }
	// parked holds each session's parked items, oldest first.
	parked map[string][]agent.QueuedInput
	// editing is the session whose queued prompt the composer holds for
	// editing, or "". The composer is shared by every session, so there
	// is at most one.
	editing string
	// dialogFor is the session the open queue dialog shows, or "".
	dialogFor string
	// held are the parked sends a restart refused, oldest first, to send
	// again once the host is back.
	held []heldSend
}

type heldSend struct {
	sessionID string
	content   string
	input     agent.QueuedInput
}

func (q *queueControls) holdForRestart(h heldSend) {
	q.parked[h.sessionID] = append(q.parked[h.sessionID], h.input)
	q.held = append(q.held, h)
}

// markHeld marks parked sends as held, to send again once the host is back.
func (q *queueControls) markHeld(held []heldSend) {
	if q == nil {
		return
	}
	q.held = append(q.held, held...)
}

// releaseHeld stops holding h and, when unpark is set, unparks it. A send
// takeHeld already took is left alone.
func (q *queueControls) releaseHeld(h heldSend, unpark bool) {
	if q == nil {
		return
	}
	i := slices.IndexFunc(q.held, func(x heldSend) bool { return reflect.DeepEqual(x, h) })
	if i < 0 {
		return
	}
	q.held = slices.Delete(q.held, i, i+1)
	if unpark {
		q.dropParked(h.sessionID, slices.IndexFunc(q.parked[h.sessionID], func(in agent.QueuedInput) bool { return reflect.DeepEqual(in, h.input) }))
	}
}

// takeHeld unparks and returns the held sends still parked; one the user
// sent or deleted meanwhile is skipped.
func (q *queueControls) takeHeld() []heldSend {
	if q == nil {
		return nil
	}
	var out []heldSend
	for _, h := range q.held {
		i := slices.IndexFunc(q.parked[h.sessionID], func(in agent.QueuedInput) bool { return reflect.DeepEqual(in, h.input) })
		if _, ok := q.dropParked(h.sessionID, i); ok {
			out = append(out, h)
		}
	}
	q.held = nil
	return out
}

// attachedParked is the parked items as an attached window's re-exec
// carries them, files included, since nothing else holds them, with the
// prompts a restart refused marked to send once it reattaches.
func (q *queueControls) attachedParked() map[string][]reload.ParkedItem {
	if q == nil || len(q.parked) == 0 {
		return nil
	}
	held := slices.Clone(q.held)
	out := make(map[string][]reload.ParkedItem, len(q.parked))
	for id, items := range q.parked {
		for _, input := range items {
			item := reload.ParkedItem{Text: input.Text, Skills: input.Skills, Untyped: input.Untyped, Forwarded: input.Forwarded}
			for _, a := range input.Attachments {
				item.Attachments = append(item.Attachments, reload.Attachment(a))
			}
			if i := slices.IndexFunc(held, func(h heldSend) bool { return h.sessionID == id && reflect.DeepEqual(h.input, input) }); i >= 0 {
				item.Held = true
				item.Sent = held[i].content
				held = slices.Delete(held, i, i+1)
			}
			out[id] = append(out[id], item)
		}
	}
	return out
}

var _ paletteFeature = (*queueControls)(nil)

func newQueueControls(host queueHost, com *common.Common, ws queueWorkspace) *queueControls {
	q := &queueControls{host: host, com: com, ws: ws, parked: make(map[string][]agent.QueuedInput)}
	q.keys.Open = key.NewBinding(key.WithKeys("alt+q"), key.WithHelp("alt+q", "edit queue"))
	q.keys.Park = key.NewBinding(key.WithKeys("alt+p"), key.WithHelp("alt+p", "park"))
	return q
}

// session is the root session the controls act on, or "" while none is
// open or a subagent is on screen.
func (q *queueControls) session() string {
	if q.host.ViewedChildSessionID() != "" {
		return ""
	}
	return q.host.SessionID()
}

// Parked returns sessionID's parked items. A nil q has none, as in UIs
// built by tests.
func (q *queueControls) Parked(sessionID string) []agent.QueuedInput {
	if q == nil {
		return nil
	}
	return q.parked[sessionID]
}

// ParkedCount counts the parked items across every session.
func (q *queueControls) ParkedCount() int {
	if q == nil {
		return 0
	}
	n := 0
	for _, items := range q.parked {
		n += len(items)
	}
	return n
}

// RestoreParked replaces the parked items, as carried across a reload.
func (q *queueControls) RestoreParked(parked map[string][]agent.QueuedInput) {
	if q == nil {
		return
	}
	q.parked = make(map[string][]agent.QueuedInput)
	for id, items := range parked {
		if len(items) > 0 {
			q.parked[id] = items
		}
	}
	q.host.Relayout()
}

// AllParked returns every session's parked items.
func (q *queueControls) AllParked() map[string][]agent.QueuedInput {
	if q == nil {
		return nil
	}
	return q.parked
}

// Editing reports whether the composer holds sessionID's edited prompt.
func (q *queueControls) Editing(sessionID string) bool {
	return q != nil && q.editing != "" && q.editing == sessionID
}

// TakeEdit reports whether the composer held sessionID's edited prompt,
// and forgets it: the send that empties the composer ends the edit.
func (q *queueControls) TakeEdit(sessionID string) bool {
	if !q.Editing(sessionID) {
		return false
	}
	q.editing = ""
	return true
}

// ComposerChanged ends an edit once the composer no longer holds it for
// its session: the draft was cleared or parked without being sent, or the
// shared composer now belongs to another session (or none).
func (q *queueControls) ComposerChanged(sessionID string, hasDraft bool) {
	if q == nil || q.editing == "" || (q.editing == sessionID && hasDraft) {
		return
	}
	q.endEdit()
}

func (q *queueControls) endEdit() {
	q.ws.AgentEndQueueEdit(q.editing)
	q.editing = ""
}

// SyncDialog releases the queue's hold once its dialog has closed by any
// route, such as a dialog that closes the front one. UI calls it after
// every update.
func (q *queueControls) SyncDialog() {
	if q == nil || q.dialogFor == "" || q.host.Dialogs().ContainsDialog(dialog.QueueID) {
		return
	}
	q.closed()
}

func (q *queueControls) hasItems(sessionID string) bool {
	return len(q.ws.AgentQueuedItems(sessionID)) > 0 || len(q.parked[sessionID]) > 0
}

// PaletteEntries implements paletteFeature.
func (q *queueControls) PaletteEntries() []*dialog.CommandItem {
	id := q.session()
	if id == "" || !q.hasItems(id) {
		return nil
	}
	entries := []*dialog.CommandItem{dialog.NewCommandItem(q.com.Styles, "edit_queue", "Edit Queue", "alt+q", actionOpenQueue{})}
	if len(q.ws.AgentQueuedItems(id)) == 0 {
		return entries
	}
	pause := dialog.NewCommandItem(q.com.Styles, "pause_queue", "Pause Queue", "", actionSetQueuePaused{paused: true})
	if q.ws.AgentQueuePaused(id) {
		pause = dialog.NewCommandItem(q.com.Styles, "resume_queue", "Resume Queue", "", actionSetQueuePaused{paused: false})
	}
	return append(entries, pause, dialog.NewCommandItem(q.com.Styles, "clear_queue", "Clear Queue", "", actionClearQueue{}))
}

// Observe implements feature. It drops a deleted session's parked items
// and keeps an open dialog's view current as prompts start and arrive.
func (q *queueControls) Observe(msg tea.Msg) tea.Cmd {
	if ev, ok := msg.(pubsub.Event[session.Session]); ok && ev.Type == pubsub.DeletedEvent {
		delete(q.parked, ev.Payload.ID)
	}
	q.SyncDialog()
	if q.dialogFor != "" {
		q.refresh()
	}
	return nil
}

// HandleMsg implements feature.
func (*queueControls) HandleMsg(tea.Msg) (tea.Cmd, bool) { return nil, false }

// HandleKey implements feature.
func (q *queueControls) HandleKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	switch {
	case key.Matches(msg, q.keys.Open):
		id := q.session()
		if id == "" || !q.hasItems(id) {
			return nil, false
		}
		return q.open(id), true
	case key.Matches(msg, q.keys.Park):
		id := q.session()
		if id == "" {
			return nil, false
		}
		input, ok := q.host.TakeComposer()
		if !ok {
			return nil, false
		}
		if input.Text == "" && !message.ContainsTextAttachment(input.Attachments) {
			// Sending it later would fail or send bare skill text, as the
			// composer's own send refuses to.
			return tea.Batch(q.host.LoadComposer(input), util.ReportWarn("Type a message before parking")), true
		}
		q.parked[id] = append(q.parked[id], input)
		q.host.Relayout()
		return util.ReportInfo("Parked; send it from the queue (alt+q)"), true
	}
	return nil, false
}

// HandleAction implements feature.
func (q *queueControls) HandleAction(action dialog.Action) (tea.Cmd, bool) {
	switch a := action.(type) {
	case actionClearQueue:
		q.host.Dialogs().CloseDialog(dialog.CommandsID)
		if id := q.session(); id != "" {
			q.open(id)
			if d, ok := q.host.Dialogs().Dialog(dialog.QueueID).(*dialog.Queue); ok {
				d.AskClear()
			}
		}
		return nil, true
	case actionSetQueuePaused:
		q.host.Dialogs().CloseDialog(dialog.CommandsID)
		if id := q.session(); id != "" {
			q.ws.AgentSetQueuePaused(id, a.paused)
			q.host.Relayout()
		}
		return nil, true
	}
	if _, ok := action.(actionOpenQueue); ok {
		q.host.Dialogs().CloseDialog(dialog.CommandsID)
		if id := q.session(); id != "" {
			return q.open(id), true
		}
		return nil, true
	}
	id := q.dialogFor
	if id == "" {
		return nil, false
	}
	var cmd tea.Cmd
	switch a := action.(type) {
	case dialog.ActionQueueClose:
		q.close()
		return nil, true
	case dialog.ActionQueueClear:
		q.ws.AgentClearQueue(id)
	case dialog.ActionQueueSetPaused:
		q.ws.AgentSetQueuePaused(id, a.Paused)
	case dialog.ActionQueueMove:
		cmd = reportNotQueued(q.ws.AgentMoveQueued(id, a.ID, a.Delta))
	case dialog.ActionQueueDelete:
		if a.Ref.Parked {
			q.dropParked(id, a.Ref.Index)
		} else {
			_, err := q.ws.AgentRemoveQueued(id, a.Ref.ID)
			cmd = reportNotQueued(err)
		}
	case dialog.ActionQueuePark:
		input, err := q.ws.AgentRemoveQueued(id, a.ID)
		if err == nil {
			q.parked[id] = append(q.parked[id], input)
		}
		cmd = reportNotQueued(err)
	case dialog.ActionQueueSendParked:
		if q.host.Reloading() {
			// The send would be frozen into the composer as rendered text.
			return util.ReportWarn(reloadInProgressMsg), true
		}
		input, ok := q.dropParked(id, a.Index)
		if !ok {
			return nil, true
		}
		// Closed first, so the send is the user's own: it isn't held by the
		// dialog, and on an idle session with nothing else startable it runs
		// at once.
		q.close()
		q.host.Relayout()
		cmd, consumed := q.host.SubmitInput(input)
		if !consumed {
			// Quit or reload: the item stays parked.
			q.parked[id] = slices.Insert(q.parked[id], min(a.Index, len(q.parked[id])), input)
		}
		return cmd, true
	case dialog.ActionQueueEdit:
		return q.edit(id, a.Ref), true
	default:
		return nil, false
	}
	if !q.hasItems(id) {
		q.close()
	} else {
		q.refresh()
	}
	q.host.Relayout()
	return cmd, true
}

// edit pulls the item out into the composer and closes the dialog. A
// queued prompt's edit pauses the queue, so what was behind it waits for
// the edited version; a parked item has no place in the queue to keep.
func (q *queueControls) edit(id string, ref dialog.QueueRef) tea.Cmd {
	if q.host.ComposerHasDraft() {
		return util.ReportWarn("Send or clear the draft before editing")
	}
	if q.editing != "" {
		// An edit whose draft was emptied to whitespace is still open; it
		// ends here, so admission's count of open edits can't drift.
		q.endEdit()
	}
	var input agent.QueuedInput
	if ref.Parked {
		var ok bool
		if input, ok = q.dropParked(id, ref.Index); !ok {
			return nil
		}
	} else {
		var err error
		if input, err = q.ws.AgentEditQueued(id, ref.ID); err != nil {
			q.refresh()
			return reportNotQueued(err)
		}
		q.editing = id
	}
	q.close()
	q.host.Relayout()
	return q.host.LoadComposer(input)
}

func (q *queueControls) dropParked(id string, i int) (agent.QueuedInput, bool) {
	items := q.parked[id]
	if i < 0 || i >= len(items) {
		return agent.QueuedInput{}, false
	}
	input := items[i]
	q.parked[id] = slices.Delete(items, i, i+1)
	if len(q.parked[id]) == 0 {
		delete(q.parked, id)
	}
	return input, true
}

func (q *queueControls) view(id string) dialog.QueueView {
	view := dialog.QueueView{
		Queued: q.ws.AgentQueuedItems(id),
		Parked: slices.Clone(q.parked[id]),
		Paused: q.ws.AgentQueuePaused(id),
	}
	view.HeldByDialog = len(view.Queued) > 0 && !view.Paused && !q.ws.AgentIsSessionBusy(id)
	return view
}

// open shows the queue dialog for id and holds its queued prompts while
// it's open, so the one the user is looking at can't start.
func (q *queueControls) open(id string) tea.Cmd {
	if q.host.Dialogs().ContainsDialog(dialog.QueueID) {
		q.host.Dialogs().BringToFront(dialog.QueueID)
		return nil
	}
	q.dialogFor = id
	q.ws.AgentSetQueueDialogOpen(id, true)
	q.host.Dialogs().OpenDialog(dialog.NewQueue(q.com, q.view(id)))
	return nil
}

func (q *queueControls) refresh() {
	if d, ok := q.host.Dialogs().Dialog(dialog.QueueID).(*dialog.Queue); ok {
		d.SetView(q.view(q.dialogFor))
	}
}

func (q *queueControls) close() {
	q.host.Dialogs().CloseDialog(dialog.QueueID)
	q.closed()
}

// closed releases the dialog's hold on the queue.
func (q *queueControls) closed() {
	if q.dialogFor == "" {
		return
	}
	q.ws.AgentSetQueueDialogOpen(q.dialogFor, false)
	q.dialogFor = ""
}

func reportNotQueued(err error) tea.Cmd {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, agent.ErrNotQueued):
		return util.ReportWarn(noLongerQueuedMsg)
	}
	return util.ReportError(fmt.Errorf("edit queue: %w", err))
}

// QueueLossWarning says what quitting drops: prompts queued in any
// session and the parked items, or "" when there are none.
func (q *queueControls) QueueLossWarning() string {
	if q == nil {
		return ""
	}
	return queueLossText(q.ws.AgentQueuedPromptsTotal(), q.ParkedCount())
}

func queueLossText(queued, parked int) string {
	var parts []string
	if queued > 0 {
		parts = append(parts, common.Count(queued, "queued prompt"))
	}
	if parked > 0 {
		parts = append(parts, common.Count(parked, "parked item"))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " and ") + " will be lost."
}

// skillNames lists the names of skill chips.
func skillNames(chips []attachments.SkillAttachment) []string {
	var names []string
	for _, chip := range chips {
		names = append(names, chip.Name)
	}
	return names
}
