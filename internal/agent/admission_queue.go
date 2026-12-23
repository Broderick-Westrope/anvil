package agent

import (
	"errors"
	"fmt"
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/message"
)

// ErrNotQueued is returned by an operation on a queued prompt that has
// already started running or been removed.
var ErrNotQueued = errors.New("no longer queued")

// QueuedInput is what the user submitted for a prompt, before skills and
// custom commands were rendered into it, so it can be handed back to the
// composer for editing.
type QueuedInput struct {
	Text        string
	Attachments []message.Attachment
	// Skills names the skill chips attached in the composer.
	Skills []string
	// EndsEdit is set on the send of a prompt pulled out of the queue to
	// edit, so admission ends the edit once the prompt has queued or been
	// claimed to run. submit clears it, so a stored input never carries it.
	// A send run in place by the session's owner ignores it; the UI never
	// sends that way.
	EndsEdit bool
	// answers, on the send of the user's answer to a chief ask, is that
	// ask and answer, which the leads its run starts were asked.
	answers *askAnswer
	// untyped is set on a prompt the user didn't type, such as one an
	// agent wrote, which no lead its run starts was asked by the user.
	untyped bool
	// forwarded is set on a message the user sent a stopped lead, which
	// went to the chief headed "About <handle>: ".
	forwarded bool
}

// Untyped returns in marked as not typed by the user: written by an agent,
// or by Anvil on the user's behalf.
func (in QueuedInput) Untyped() QueuedInput {
	in.untyped = true
	return in
}

// AsForward returns in marked as a message the user sent a stopped lead,
// forwarded to the chief headed "About <handle>: ".
func (in QueuedInput) AsForward() QueuedInput {
	in.forwarded = true
	return in
}

// Forwarded says whether in is marked as a forward (AsForward).
func (in QueuedInput) Forwarded() bool {
	return in.forwarded
}

// QueuedItem is one of the user's prompts waiting in a session's queue.
type QueuedItem struct {
	ID    string
	Input QueuedInput
}

// userQueue is what admission keeps about a session's queued user prompts
// besides the jobs themselves.
type userQueue struct {
	// paused holds the prompts. The user's toggle, pulling a prompt out to
	// edit, and a failed or cancelled user turn set it. It only holds
	// while there is something to protect, a queued prompt or an open
	// edit, so tidy lifts it once both are gone.
	paused bool
	// dialogOpen holds the prompts while the queue dialog shows them,
	// apart from paused so closing the dialog can't lift a pause set
	// meanwhile.
	dialogOpen bool
	// editing counts prompts pulled out to edit and not yet sent or
	// discarded. (A send's end can arrive after the next edit has
	// started, hence a count.)
	editing int
}

// userQueue returns id's state, creating it. The caller holds a.mu.
func (a *admission) userQueue(id string) *userQueue {
	uq := a.userQueues[id]
	if uq == nil {
		uq = &userQueue{}
		a.userQueues[id] = uq
	}
	return uq
}

// tidy lifts id's pause once it has nothing left to hold, and forgets
// state that has gone back to the zero value. Every change that removes a
// user prompt or ends an edit calls it. The caller holds a.mu.
func (a *admission) tidy(id string) {
	uq := a.userQueues[id]
	if uq == nil {
		return
	}
	if uq.paused && !a.somethingToHold(id) {
		uq.paused = false
		a.noteQueue(id)
	}
	if *uq == (userQueue{}) {
		delete(a.userQueues, id)
	}
}

// pause holds id's queued user prompts if there are any. A prompt queued
// to run past an earlier pause doesn't run past this one. The caller holds
// a.mu.
func (a *admission) pause(id string) {
	if !a.somethingToHold(id) {
		return
	}
	if uq := a.userQueue(id); !uq.paused {
		uq.paused = true
		a.noteQueue(id)
	}
	for i := range a.queues[id] {
		a.queues[id][i].pastPause = false
	}
}

// somethingToHold reports whether id's pause has anything to protect: a
// queued user prompt or an open edit. The caller holds a.mu.
func (a *admission) somethingToHold(id string) bool {
	return a.hasUserPrompts(id) || (a.userQueues[id] != nil && a.userQueues[id].editing > 0)
}

// hasUserPrompts reports whether any user prompt is queued on id. The
// caller holds a.mu.
func (a *admission) hasUserPrompts(id string) bool {
	return slices.ContainsFunc(a.queues[id], submission.isUserPrompt)
}

// sentPastPause reports whether the user's prompt submitted to id now is
// a send on an idle session that has to queue anyway (behind a hold, or
// behind work left queued there), or a send while a run they cancelled
// is still unwinding, or one that yields (an idle compaction) is. Either
// way it runs past the pause once it can, as an idle send does. The
// caller holds a.mu.
func (a *admission) sentPastPause(id string) bool {
	owner := a.owners[id]
	return owner == nil || owner.cancelled || owner.yields
}

// queuedItems lists the user's prompts queued on id, in the order they
// run: what the queue pill and dialog show.
func (a *admission) queuedItems(id string) []QueuedItem {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.itemsLocked(id)
}

func (a *admission) turnQueued(id, turnID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.ContainsFunc(a.queues[id], func(job submission) bool { return job.turnID == turnID })
}

// queuedItemsBySession lists the user's queued prompts of every session
// that has any, as a reload carries them.
func (a *admission) queuedItemsBySession() map[string][]QueuedItem {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string][]QueuedItem)
	for id := range a.queues {
		if items := a.itemsLocked(id); len(items) > 0 {
			out[id] = items
		}
	}
	return out
}

// itemsLocked is queuedItems for a caller holding a.mu.
func (a *admission) itemsLocked(id string) []QueuedItem {
	var items []QueuedItem
	for _, job := range a.queues[id] {
		if job.isUserPrompt() {
			input := job.input
			input.Attachments = slices.Clone(input.Attachments)
			input.Skills = slices.Clone(input.Skills)
			items = append(items, QueuedItem{ID: job.id, Input: input})
		}
	}
	return items
}

// queuedCount counts the user's prompts queued on id.
func (a *admission) queuedCount(id string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.countUserPrompts(id)
}

func (a *admission) countUserPrompts(id string) int {
	n := 0
	for _, job := range a.queues[id] {
		if job.isUserPrompt() {
			n++
		}
	}
	return n
}

// queuedTotal counts the user's prompts queued across every session.
func (a *admission) queuedTotal() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for id := range a.queues {
		n += a.countUserPrompts(id)
	}
	return n
}

// paused reports whether id's queued user prompts are paused.
func (a *admission) paused(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.userQueues[id] != nil && a.userQueues[id].paused
}

// pausedLocked is paused for a caller holding a.mu.
func (a *admission) pausedLocked(id string) bool {
	return a.userQueues[id] != nil && a.userQueues[id].paused
}

// indexOf finds the queued user prompt itemID on id. The caller holds
// a.mu.
func (a *admission) indexOf(id, itemID string) (int, error) {
	i := slices.IndexFunc(a.queues[id], func(job submission) bool { return job.id == itemID && job.isUserPrompt() })
	if i < 0 {
		return 0, fmt.Errorf("queued prompt %s: %w", itemID, ErrNotQueued)
	}
	return i, nil
}

// take removes the queued user prompt itemID, which leaves without
// running for reason. The caller holds a.mu.
func (a *admission) take(id, itemID, reason string) (QueuedInput, error) {
	i, err := a.indexOf(id, itemID)
	if err != nil {
		return QueuedInput{}, err
	}
	job := a.queues[id][i]
	a.queues[id] = slices.Delete(a.queues[id], i, i+1)
	a.noteQueue(id)
	a.noteDropped(id, reason, job)
	if len(a.queues[id]) == 0 {
		delete(a.queues, id)
	}
	return job.input, nil
}

// removeQueued removes the queued user prompt itemID and returns what the
// user submitted. Removing the last one lifts the pause, unless an edit is
// open.
func (a *admission) removeQueued(id, itemID string) (QueuedInput, error) {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	input, err := a.take(id, itemID, DropRemoved)
	a.tidy(id)
	return input, err
}

// editQueued pulls the queued user prompt itemID out for editing and
// pauses the queue, so the prompts behind it wait for the edited version.
func (a *admission) editQueued(id, itemID string) (QueuedInput, error) {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	input, err := a.take(id, itemID, DropEdited)
	if err != nil {
		return QueuedInput{}, err
	}
	a.userQueue(id).editing++
	a.noteQueue(id)
	a.pause(id)
	return input, nil
}

// endEdit tells admission the composer no longer holds an edited prompt.
// The pause then lifts if nothing is queued.
func (a *admission) endEdit(id string) {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.endEditLocked(id)
}

// endEditLocked is endEdit for a caller holding a.mu.
func (a *admission) endEditLocked(id string) {
	if uq := a.userQueues[id]; uq != nil && uq.editing > 0 {
		uq.editing--
		a.noteQueue(id)
	}
	a.tidy(id)
}

// moveQueued swaps the queued user prompt itemID with the user prompt
// delta (-1 or 1) places away, if there is one. Other work keeps its slot
// in the queue.
func (a *admission) moveQueued(id, itemID string, delta int) error {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	i, err := a.indexOf(id, itemID)
	if err != nil {
		return err
	}
	q := a.queues[id]
	for j := i + delta; j >= 0 && j < len(q); j += delta {
		if q[j].isUserPrompt() {
			q[i], q[j] = q[j], q[i]
			a.noteQueue(id)
			return nil
		}
	}
	// Already first or last: nothing to swap with.
	return nil
}

// setPaused pauses or resumes id's queued user prompts at the user's
// request. Pausing with nothing queued does nothing; resuming an idle
// session starts the first of them.
func (a *admission) setPaused(id string, paused bool) {
	a.mu.Lock()
	if paused {
		a.pause(id)
		a.mu.Unlock()
		a.flushNotes()
		return
	}
	if uq := a.userQueues[id]; uq != nil && uq.paused {
		uq.paused = false
		a.noteQueue(id)
	}
	a.tidy(id)
	a.unlockAndStart(id)
}

// setDialogOpen holds id's queued user prompts while the queue dialog is
// open. Closing it starts the next job on an idle session, unless the
// user's pause still holds the prompts.
func (a *admission) setDialogOpen(id string, open bool) {
	a.mu.Lock()
	if uq := a.userQueue(id); uq.dialogOpen != open {
		uq.dialogOpen = open
		a.noteQueue(id)
	}
	a.tidy(id)
	if open {
		a.mu.Unlock()
		a.flushNotes()
		return
	}
	a.unlockAndStart(id)
}

// unlockAndStart releases a.mu, which the caller holds, tells onQueue
// what changed, then starts the next job on id if the session was idle
// and unheld.
func (a *admission) unlockAndStart(id string) {
	job, owner := a.startable(id)
	a.mu.Unlock()
	a.flushNotes()
	if owner != nil {
		a.start(owner, job)
	}
}

// clear drops the user's queued prompts on a session, at their request
// from the queue dialog or palette, and lifts the pause unless an edit is
// open. Silent work (a metadata entry, say), continuations and awaited
// turns aren't the user's to clear, so they stay queued and run once the
// session is free.
func (a *admission) clear(id string) {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dropFromQueue(id, DropCleared, submission.isUserPrompt)
}

// cancel stops the session's run. It drops a queued continuation, since
// that's the work just stopped, and keeps the user's queued prompts but
// pauses them, so a stop neither loses them nor lets them run on. Prompts
// the user sends while the run unwinds are their next request and run
// once it stops. An awaited turn is stopped by cancelling its caller.
func (a *admission) cancel(id string) {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dropFromQueue(id, DropCancelled, func(job submission) bool { return job.continuation && !isAwaitedTurn(job) })
	a.pause(id)
	// Cancelled under the lock, so continueWith sees either the queue
	// before it was cleared or the cancelled context, never neither.
	if owner := a.owners[id]; owner != nil {
		owner.cancelled = true
		owner.cancel()
	}
}

// dropFromQueue removes the jobs drop picks from id's queue, which leave
// without running for reason. The caller holds a.mu.
func (a *admission) dropFromQueue(id, reason string, drop func(submission) bool) {
	var dropped []submission
	a.queues[id] = slices.DeleteFunc(a.queues[id], func(job submission) bool {
		if !drop(job) {
			return false
		}
		dropped = append(dropped, job)
		return true
	})
	if len(dropped) > 0 {
		a.noteQueue(id)
		a.noteDropped(id, reason, dropped...)
	}
	if len(a.queues[id]) == 0 {
		delete(a.queues, id)
	}
	a.tidy(id)
}

// forget drops everything admission keeps for a deleted session: its
// queue, pause, edits and dialog hold.
func (a *admission) forget(id string) {
	a.mu.Lock()
	dropped := a.queues[id]
	if _, ok := a.userQueues[id]; ok || len(dropped) > 0 {
		a.noteQueue(id)
	}
	a.noteDropped(id, DropForgotten, dropped...)
	delete(a.queues, id)
	delete(a.userQueues, id)
	a.mu.Unlock()
	a.flushNotes()
	cancelAwaited(dropped)
}
