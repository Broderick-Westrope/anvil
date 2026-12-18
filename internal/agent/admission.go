package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/jobstore"
)

type ownerKey struct{}

type submissionOwner struct {
	onFinish       func()
	onIdle         func()
	handoffOnError bool
	sessionID      string
	ctx            context.Context
	cancel         context.CancelFunc
	// parent is the context the owner was claimed with; a continuation of
	// an awaited submission runs under it too.
	parent context.Context
	// done receives the result of an awaited submission. A continuation
	// takes it over, so the submitter gets the result of the finished work.
	done chan<- submissionResult
	// continued is set when the owner's work queued a continuation, which
	// runs next even while the session is held: it's the same logical
	// work, so a hold waits for it rather than cutting it off.
	continued bool
	// userTurn is set while the owner runs the user's own turn: their
	// prompt, or its continuation (the resume after auto-compaction).
	userTurn bool
	// cancelled is set when the user cancelled the owner's run, which
	// paused the prompts queued behind it; prompts sent while it unwinds
	// are the user's next request, so they run past that pause.
	cancelled bool
	// unwatched is set on runs admission started itself, and the runs
	// chained after them, whose failures nobody else hears.
	unwatched bool
	// turnID and continuesUserTurn are the running job's, for its resume
	// marker if a restart stops it.
	turnID            string
	continuesUserTurn bool
	// cancelCause cancels the owner's run with a cause; cancel is it with
	// none.
	cancelCause context.CancelCauseFunc
	// compacting is set while the owner's run compacts the session, which
	// a drain gives longer to finish.
	compacting atomic.Bool
}

type submission struct {
	prompt    string
	exclusive bool
	run       func(context.Context) (*fantasy.AgentResult, error)
	// done is set for awaited submissions, which receive their own result
	// here rather than whatever ran last in the session.
	done chan<- submissionResult
	// ctx is the submitter's context for an awaited submission, so the
	// run can be cancelled by its submitter even after it was queued.
	ctx context.Context
	// continuation marks work queued by continueWith.
	continuation bool
	// continuesUserTurn marks a continuation of the user's own turn,
	// whose failure pauses the queue as the turn's would.
	continuesUserTurn bool
	// pastPause marks the user's send that would have run straight away
	// but for a hold, the open dialog or a cancelled run still unwinding:
	// it starts past their pause once that clears (sentPastPause).
	pastPause bool
	// silent marks work that isn't a prompt, which the queue doesn't list.
	silent bool
	// wake marks a run started for job events rather than a prompt.
	wake bool
	// id identifies a queued job for the user's queue operations.
	id string
	// input is what the user submitted, handed back when they edit it.
	input QueuedInput
	// turnID identifies the turn for the turn observer; work run in place
	// under the session's owner has none.
	turnID string
	// resumes is the turn a restart stopped that this job resumes.
	resumes string
}

// isUserPrompt reports whether job is one of the user's own prompts: what
// the queue lists, the user's pause holds and clearing drops. Exclusive
// work (compaction) never queues, so it isn't one either.
func (job submission) isUserPrompt() bool {
	return !job.silent && !job.continuation && !job.wake && !job.exclusive && !isAwaitedTurn(job)
}

// TurnEvent reports a turn starting to run, with Started set, or ending:
// its run returned, with Err set when it failed or was cancelled, or, with
// Dropped set, its queued item left the queue without running for Reason.
// Each turn has exactly one end, after its start if it ran.
type TurnEvent struct {
	SessionID string
	TurnID    string
	// Started marks a turn starting to run; otherwise the event is its
	// end, or with Dropped its leaving the queue without running.
	Started bool
	// Resumes, on a start, is the turn a restart stopped that this one
	// resumes.
	Resumes string
	Err     error
	Dropped bool
	Reason  string
	// DeferredToolCallIDs, on the end of a turn a restart stopped, are the
	// tool calls it deferred, which wait for its resume.
	DeferredToolCallIDs []string
}

// Reasons a queued turn left the queue without running.
const (
	DropRemoved   = "removed"
	DropEdited    = "edited"
	DropCleared   = "cleared"
	DropCancelled = "cancelled"
	DropForgotten = "forgotten"
	DropWithdrawn = "withdrawn"
)

// TurnTicket is how a submission was admitted: its turn ID, and whether
// it queued rather than starting straight away.
type TurnTicket struct {
	TurnID string
	Queued bool
}

type submissionResult struct {
	result *fantasy.AgentResult
	err    error
}

type admission struct {
	// dirCheck, when set, refuses work while it fails (WithDirCheck).
	dirCheck func() error
	mu       sync.Mutex
	owners   map[string]*submissionOwner
	queues   map[string][]submission
	// held counts the active holds on each session. While a session is
	// held, no new run starts in it; submissions queue instead.
	held map[string]int
	// ownerGone is closed, and reset, whenever an owner releases its
	// session, waking holds waiting for in-flight runs to finish.
	ownerGone chan struct{}
	lifetime  context.Context
	// userQueues keeps the state of each session's queued user prompts
	// besides the jobs themselves (admission_queue.go).
	userQueues map[string]*userQueue
	nextID     int
	// onUnwatchedError hears the failure of work admission started on its
	// own goroutine with nobody waiting on its result, such as a prompt
	// started by resuming the queue, so it isn't lost. It may be nil.
	onUnwatchedError func(sessionID string, err error)
	// gate admits a run started on its own goroutine (an awaited
	// submission on an idle session, or queued work after a hold). The
	// coordinator uses it so those runs count as active for Pause. It
	// must return once ctx ends.
	gate func(ctx context.Context) (release func(), err error)
	// onBusy hears each session's runs start and end, in order, never
	// under mu. It may be nil.
	onBusy func(sessionID string, busy bool)
	// busyChanges are the changes onBusy hasn't heard yet, guarded by mu;
	// busyMu keeps them in order across flushes.
	busyChanges []SessionBusyChanged
	busyMu      sync.Mutex
	// onQueue hears that a session's queued prompts, their order, its
	// pause, its dialog hold or its open edits changed, after the change
	// and never under mu. It is guarded by mu and may be nil.
	onQueue func(sessionID string)
	// onTurn hears each turn start and end, or its queued item leave
	// without running, after the change and never under mu. It is
	// guarded by mu and may be nil.
	onTurn   func(TurnEvent)
	nextTurn int
	// deferred holds each session's tool calls its last turn deferred for
	// a restart, until its next turn starts; guarded by mu.
	deferred map[string][]string
	// epoch qualifies turn IDs, so a process after an exec, whose counter
	// starts again, never reuses one; "" leaves them bare.
	epoch string
	// notes are the changes onQueue and onTurn haven't heard yet, in the
	// order they happened, guarded by mu; notesMu keeps them in order
	// across flushes.
	notes   []admissionNote
	notesMu sync.Mutex
	// runners claims each session this process runs, so no other process
	// runs it meanwhile; nil means sessions aren't claimed. runnerMu
	// orders its claims and releases. claimed holds the sessions this
	// process has claimed, and claiming counts the submissions between
	// their claim and their admission, whose claims stay; both are guarded
	// by mu.
	runners  *jobstore.SessionRunners
	runnerMu sync.Mutex
	claimed  map[string]bool
	claiming map[string]int
	// onClaims hears each change to claimed, after it and never under mu.
	// It is guarded by mu and may be nil.
	onClaims func()
	// draining is set while a restart drains this process: no top-level
	// work or wake starts, and running turns stop after their step. It's
	// written under mu, and turns read it without.
	draining atomic.Bool
	// keepClaims, guarded by mu, keeps every claim while a restart's drain
	// or resume runs: a drained session has no run or queue here, but a
	// marker or carried prompt only this instance resumes.
	keepClaims bool
}

// admissionNote is a change for flushNotes: a turn event when turn is
// set, otherwise a change to sessionID's queue.
type admissionNote struct {
	sessionID string
	turn      *TurnEvent
}

func newAdmission(ctx context.Context) *admission {
	return &admission{
		owners:     make(map[string]*submissionOwner),
		queues:     make(map[string][]submission),
		held:       make(map[string]int),
		userQueues: make(map[string]*userQueue),
		claimed:    make(map[string]bool),
		claiming:   make(map[string]int),
		lifetime:   ctx,
		gate:       func(context.Context) (func(), error) { return func() {}, nil },
	}
}

func (a *admission) claim(ctx context.Context, id string) *submissionOwner {
	parent := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	owner := &submissionOwner{sessionID: id, cancel: func() { cancel(nil) }, cancelCause: cancel, parent: parent}
	owner.ctx = context.WithValue(ctx, ownerKey{}, owner)
	a.owners[id] = owner
	a.noteBusy(id, true)
	return owner
}

// noteBusy queues a busy change for flushBusy. The caller holds a.mu.
func (a *admission) noteBusy(id string, busy bool) {
	if a.onBusy != nil {
		a.busyChanges = append(a.busyChanges, SessionBusyChanged{SessionID: id, Busy: busy})
	}
}

// flushBusy tells onBusy the changes queued so far. The caller must not
// hold a.mu.
func (a *admission) flushBusy() {
	a.busyMu.Lock()
	defer a.busyMu.Unlock()
	a.mu.Lock()
	changes := a.busyChanges
	a.busyChanges = nil
	a.mu.Unlock()
	for _, change := range changes {
		a.onBusy(change.SessionID, change.Busy)
	}
}

// setQueueObserver sets onQueue; nil stops it.
func (a *admission) setQueueObserver(fn func(sessionID string)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.onQueue = fn
}

func (a *admission) setBusyObserver(fn func(id string, busy bool)) {
	a.busyMu.Lock()
	defer a.busyMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.onBusy = fn
}

// setTurnObserver sets onTurn; nil stops it.
func (a *admission) setTurnObserver(fn func(TurnEvent)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.onTurn = fn
}

// noteQueue queues a change to id's queue for flushNotes. The caller
// holds a.mu.
func (a *admission) noteQueue(id string) {
	if a.onQueue == nil {
		return
	}
	if n := len(a.notes); n > 0 && a.notes[n-1].turn == nil && a.notes[n-1].sessionID == id {
		return
	}
	a.notes = append(a.notes, admissionNote{sessionID: id})
}

// noteTurn queues a turn event for flushNotes. Work admitted without a
// turn ID has no events. The caller holds a.mu.
func (a *admission) noteTurn(event TurnEvent) {
	if a.onTurn == nil || event.TurnID == "" {
		return
	}
	a.notes = append(a.notes, admissionNote{sessionID: event.SessionID, turn: &event})
}

// noteDropped notes a turn event for each of jobs, queued on id, which
// left the queue without running for reason. The caller holds a.mu.
func (a *admission) noteDropped(id string, reason string, jobs ...submission) {
	for _, job := range jobs {
		a.noteTurn(TurnEvent{SessionID: id, TurnID: job.turnID, Dropped: true, Reason: reason})
	}
}

// flushNotes tells onQueue and onTurn the changes queued so far, then
// releases the claims of sessions those changes left idle. The caller
// must not hold a.mu.
func (a *admission) flushNotes() {
	a.tellNotes()
	a.releaseIdle()
}

// tellNotes tells onQueue and onTurn the changes queued so far.
func (a *admission) tellNotes() {
	a.notesMu.Lock()
	defer a.notesMu.Unlock()
	a.mu.Lock()
	onQueue, onTurn, notes := a.onQueue, a.onTurn, a.notes
	a.notes = nil
	a.mu.Unlock()
	for _, note := range notes {
		switch {
		case note.turn != nil && onTurn != nil:
			onTurn(*note.turn)
		case note.turn == nil && onQueue != nil:
			onQueue(note.sessionID)
		}
	}
}

// checkAndClaim checks the directory, then claims id's runner
// (claimRunner).
func (a *admission) checkAndClaim(ctx context.Context, id string) (func(), error) {
	if a.dirCheck != nil {
		if err := a.dirCheck(); err != nil {
			return nil, err
		}
	}
	return a.claimRunner(ctx, id)
}

// claimRunner claims id for this process before work is admitted to it,
// unless this process holds it already. It fails with a *WrongHostError
// when another live process holds it. Until the returned done is called,
// once the work is admitted or refused, the claim stays even while the
// session looks idle.
func (a *admission) claimRunner(ctx context.Context, id string) (done func(), err error) {
	if a.runners == nil {
		return func() {}, nil
	}
	a.mu.Lock()
	a.claiming[id]++
	held := a.claimed[id]
	a.mu.Unlock()
	done = func() {
		a.endClaiming(id)
		a.releaseIdle()
	}
	if held {
		return done, nil
	}
	a.runnerMu.Lock()
	defer a.runnerMu.Unlock()
	a.mu.Lock()
	held = a.claimed[id]
	a.mu.Unlock()
	if held {
		return done, nil
	}
	holder, ok, err := a.runners.Claim(ctx, id)
	if err == nil && !ok {
		err = &WrongHostError{PID: holder.PID}
	}
	if err != nil {
		a.endClaiming(id)
		return nil, err
	}
	a.mu.Lock()
	a.claimed[id] = true
	a.mu.Unlock()
	a.tellClaims()
	return done, nil
}

// setClaimObserver sets fn to hear each change to the sessions this
// process claims, after claimedSessions shows it; nil stops it.
func (a *admission) setClaimObserver(fn func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.onClaims = fn
}

// claimedSessions returns, sorted, the sessions this process claims.
func (a *admission) claimedSessions() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(maps.Keys(a.claimed))
}

// tellClaims tells onClaims the claimed sessions changed. The caller must
// not hold a.mu.
func (a *admission) tellClaims() {
	a.mu.Lock()
	onClaims := a.onClaims
	a.mu.Unlock()
	if onClaims != nil {
		onClaims()
	}
}

// endClaiming ends one submission's wait between claiming id and its
// admission.
func (a *admission) endClaiming(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.claiming[id]--; a.claiming[id] <= 0 {
		delete(a.claiming, id)
	}
}

// releaseIdle releases the claims of sessions with no run and no queued
// work in this process. The caller must not hold a.mu or a.runnerMu.
func (a *admission) releaseIdle() {
	if a.runners == nil {
		return
	}
	a.mu.Lock()
	idle := a.idleClaimsLocked()
	a.mu.Unlock()
	if len(idle) == 0 {
		return
	}
	a.runnerMu.Lock()
	defer a.runnerMu.Unlock()
	a.mu.Lock()
	idle = a.idleClaimsLocked()
	for _, id := range idle {
		delete(a.claimed, id)
	}
	a.mu.Unlock()
	// A release that fails leaves a row a later claim judges by this
	// process's liveness, so it's logged rather than retried.
	ctx := context.WithoutCancel(a.lifetime)
	for _, id := range idle {
		if err := a.runners.Release(ctx, id); err != nil {
			slog.Warn("Releasing session claim", "session", id, "error", err)
		}
	}
	if len(idle) > 0 {
		a.tellClaims()
	}
}

// idleClaimsLocked returns, sorted, the claimed sessions with no run, no
// queued work and no submission on its way, none while claims are kept.
// The caller holds a.mu.
func (a *admission) idleClaimsLocked() []string {
	if a.keepClaims {
		return nil
	}
	var idle []string
	for id := range a.claimed {
		if a.owners[id] == nil && len(a.queues[id]) == 0 && a.claiming[id] == 0 {
			idle = append(idle, id)
		}
	}
	slices.Sort(idle)
	return idle
}

// flush tells onBusy, onQueue and onTurn the changes queued so far. The
// caller must not hold a.mu.
func (a *admission) flush() {
	a.flushBusy()
	a.flushNotes()
}

// claimFor claims the session for a queued job, under the job's own
// context when it has one.
func (a *admission) claimFor(job submission, id string) *submissionOwner {
	ctx := a.lifetime
	if job.ctx != nil {
		ctx = job.ctx
	}
	return a.claim(ctx, id)
}

// submitAwait submits job and waits for its own result. If the session is
// busy the job queues behind earlier work; work queued after it runs once
// it finishes, without delaying the result. Unlike submit, it never
// returns early for a queued job.
func (a *admission) submitAwait(ctx context.Context, id string, job submission) (*fantasy.AgentResult, error) {
	a.mu.Lock()
	if owner, ok := ctx.Value(ownerKey{}).(*submissionOwner); ok {
		// Already running as this session's owner, e.g. the coordinator's
		// run calling the session agent: run in place, as submit does.
		valid := owner.sessionID == id && a.owners[id] == owner
		a.mu.Unlock()
		if !valid {
			return nil, fmt.Errorf("invalid submission owner: %w", ErrSessionBusy)
		}
		return job.run(ctx)
	}
	a.mu.Unlock()
	done := make(chan submissionResult, 1)
	job.done, job.ctx = done, ctx
	a.mu.Lock()
	if err := ctx.Err(); err != nil {
		a.mu.Unlock()
		return nil, err
	}
	// The job joins the queue and, on an idle session, the picker starts
	// the first job not held back: the job itself, unless earlier work is
	// still waiting. (An awaited turn is never a user prompt, so a paused
	// queue never strands it.)
	a.enqueue(id, job)
	next, owner := a.startable(id)
	a.mu.Unlock()
	a.flushNotes()
	if owner != nil {
		a.start(owner, next)
	}
	select {
	case res := <-done:
		return res.result, res.err
	case <-ctx.Done():
		if a.withdraw(id, done) {
			return nil, ctx.Err()
		}
		// Already running: its context is ours, so it ends promptly.
		res := <-done
		return res.result, res.err
	}
}

// start runs an already claimed job on its own goroutine once the gate
// admits it. If the owner's context ends first, the job completes with
// that error through execute, so its submitter hears back, the session is
// released and the queue moves on as after any other failed run.
func (a *admission) start(owner *submissionOwner, job submission) {
	owner.unwatched = true
	go func() {
		release, err := a.gate(owner.ctx)
		if err != nil {
			job.run = func(context.Context) (*fantasy.AgentResult, error) { return nil, err }
		} else {
			defer release()
		}
		_, _ = a.execute(owner, job)
	}()
}

// endedWithoutFailure reports whether a run that returned err didn't fail:
// it finished, or a restart stopped it to resume afterwards. Neither
// reportUnwatched nor coordinator.reportFailure reports such a run, and
// it doesn't pause the prompts behind it.
func endedWithoutFailure(err error) bool {
	return err == nil || errors.Is(err, ErrRestarting)
}

// unwatchedUserTurn reports whether the owner runs a user turn admission
// started itself. Admission reports such a turn's failure, so the
// coordinator's own report (reportFailure) skips it.
func (o *submissionOwner) unwatchedUserTurn() bool { return o.unwatched && o.userTurn }

// reportUnwatched tells onUnwatchedError about a failed user turn that
// nobody waits on. Silent work and wakes aren't turns the user sees, and
// an awaited turn's caller hears its own result.
func (a *admission) reportUnwatched(owner *submissionOwner, job submission, err error) {
	if endedWithoutFailure(err) || !owner.unwatchedUserTurn() || job.done != nil ||
		errors.Is(err, context.Canceled) || a.onUnwatchedError == nil {
		return
	}
	a.onUnwatchedError(owner.sessionID, err)
}

// withdraw removes a still-queued awaited submission.
func (a *admission) withdraw(id string, done chan<- submissionResult) bool {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, job := range a.queues[id] {
		if job.done == done {
			a.queues[id] = append(a.queues[id][:i:i], a.queues[id][i+1:]...)
			a.noteQueue(id)
			a.noteDropped(id, DropWithdrawn, job)
			return true
		}
	}
	return false
}

// continueWith queues job to continue the owner's work after it finishes,
// such as resuming after auto-compaction. If the owner's submission is
// awaited, the continuation runs next and its submitter gets the
// continuation's result instead.
func (a *admission) continueWith(ctx context.Context, id string, job submission) {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil {
		// The work was cancelled (Esc, abort) before it could register its
		// continuation; cancelling means stop, so it doesn't continue.
		return
	}
	job.continuation = true
	job.turnID = a.newTurnID()
	owner, ok := ctx.Value(ownerKey{}).(*submissionOwner)
	if ok && owner != nil && owner.sessionID == id {
		owner.continued = true
		job.continuesUserTurn = owner.userTurn
	}
	if !ok || owner == nil || owner.sessionID != id || owner.done == nil {
		a.queues[id] = append(a.queues[id], job)
		a.noteQueue(id)
		return
	}
	job.done, job.ctx = owner.done, owner.parent
	owner.done = nil
	a.queues[id] = append([]submission{job}, a.queues[id]...)
	a.noteQueue(id)
}

// ownsWithNothingWaiting reports whether ctx's run owns the session, isn't
// an awaited submission, and has nothing that could start or hold behind
// it (paused prompts can't start). Work it then runs in place under ctx
// is part of the same run: cancelling it cancels that work too.
func (a *admission) ownsWithNothingWaiting(ctx context.Context, id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	owner, _ := ctx.Value(ownerKey{}).(*submissionOwner)
	return owner != nil && a.owners[id] == owner && owner.done == nil &&
		a.nextIndex(id) < 0 && a.held[id] == 0 && ctx.Err() == nil
}

func (a *admission) submit(ctx context.Context, id string, job submission) (*fantasy.AgentResult, error) {
	a.mu.Lock()
	if owner, ok := ctx.Value(ownerKey{}).(*submissionOwner); ok {
		valid := owner.sessionID == id && a.owners[id] == owner
		a.mu.Unlock()
		if !valid {
			return nil, fmt.Errorf("invalid submission owner: %w", ErrSessionBusy)
		}
		return job.run(ctx)
	}
	a.mu.Unlock()
	claimed, err := a.checkAndClaim(ctx, id)
	if err != nil {
		return nil, a.refuse(id, job, err)
	}
	a.mu.Lock()
	adm, err := a.admitLocked(ctx, id, job)
	claimed()
	if err != nil || adm.owner == nil {
		return nil, err
	}
	return a.execute(adm.owner, adm.next)
}

// submitDetached admits job as submit does, but returns at once: a job
// that starts now runs on its own goroutine, and its failure is reported
// as unwatched work's is. It never runs in place under ctx's owner.
func (a *admission) submitDetached(ctx context.Context, id string, job submission) (TurnTicket, error) {
	claimed, err := a.checkAndClaim(ctx, id)
	if err != nil {
		return TurnTicket{}, a.refuse(id, job, err)
	}
	a.mu.Lock()
	adm, err := a.admitLocked(ctx, id, job)
	claimed()
	if err != nil {
		return TurnTicket{}, err
	}
	if adm.owner != nil {
		a.start(adm.owner, adm.next)
	}
	return TurnTicket{TurnID: adm.turnID, Queued: adm.next.turnID != adm.turnID}, nil
}

// refuse ends the edit of a send refused before admission, and returns
// err.
func (a *admission) refuse(id string, job submission, err error) error {
	if job.input.EndsEdit {
		a.endEdit(id)
	}
	return err
}

// admitted is what admitLocked decided: the submitted job's turn ID, and
// the job to run now with its claimed owner, if any. That job is the
// submitted one unless earlier queued work was due first.
type admitted struct {
	turnID string
	next   submission
	owner  *submissionOwner
}

// admitLocked queues job on id or claims id to run it, then unlocks a.mu,
// which the caller holds, and tells the observers what changed. The
// caller executes the returned job when the owner is set.
func (a *admission) admitLocked(ctx context.Context, id string, job submission) (admitted, error) {
	if err := ctx.Err(); err != nil {
		if job.input.EndsEdit {
			a.endEditLocked(id)
		}
		a.mu.Unlock()
		a.flushNotes()
		return admitted{}, err
	}
	// Sending an edited prompt ends its edit once the prompt has either
	// queued, which keeps the pause, or been claimed to run, which lifts
	// it unless other prompts are queued.
	endsEdit := job.input.EndsEdit
	job.input.EndsEdit = false
	unlock := func() {
		if endsEdit {
			a.endEditLocked(id)
		}
		a.mu.Unlock()
		a.flushNotes()
	}
	if a.owners[id] != nil || a.held[id] > 0 || a.nextIndex(id) >= 0 || a.heldByDrain(job) {
		if job.exclusive {
			a.mu.Unlock()
			return admitted{}, fmt.Errorf("admitting submission: %w", ErrSessionBusy)
		}
		if job.isUserPrompt() && a.sentPastPause(id) {
			job.pastPause = true
		}
		adm := admitted{turnID: a.enqueue(id, job)}
		if a.owners[id] != nil || a.held[id] > 0 {
			unlock()
			return adm, nil
		}
		i := a.nextIndex(id)
		if i < 0 {
			// The lifetime ended in between: nothing starts any more.
			unlock()
			return adm, nil
		}
		adm.next = a.queues[id][i]
		a.queues[id] = slices.Delete(a.queues[id], i, i+1)
		a.noteQueue(id)
		a.tidy(id)
		adm.owner = a.claim(ctx, id)
		unlock()
		return adm, nil
	} else if job.isUserPrompt() && a.hasUserPrompts(id) && a.userQueues[id] != nil && a.userQueues[id].dialogOpen {
		// Only paused prompts wait on this idle session, and the dialog
		// showing them is open: the new prompt joins them until it closes,
		// then runs past the user's pause like any idle send.
		job.pastPause = true
		adm := admitted{turnID: a.enqueue(id, job)}
		unlock()
		return adm, nil
	}
	// The user's own send on an idle session runs straight away, even past
	// a paused queue: they pressed enter on a session doing nothing.
	job.turnID = a.newTurnID()
	adm := admitted{turnID: job.turnID, next: job, owner: a.claim(ctx, id)}
	unlock()
	return adm, nil
}

// enqueue appends job to id's queue, giving it an ID and a turn ID, which
// it returns. A prompt that didn't come from the editor is handed back as
// its rendered text. The caller holds a.mu.
func (a *admission) enqueue(id string, job submission) string {
	a.nextID++
	job.id = fmt.Sprintf("q%d", a.nextID)
	job.turnID = a.newTurnID()
	if job.isUserPrompt() && job.input.Text == "" && len(job.input.Attachments) == 0 && len(job.input.Skills) == 0 {
		job.input.Text = job.prompt
	}
	a.queues[id] = append(a.queues[id], job)
	a.noteQueue(id)
	return job.turnID
}

// newTurnID returns the next turn ID. The caller holds a.mu.
func (a *admission) newTurnID() string {
	a.nextTurn++
	id := fmt.Sprintf("t%d", a.nextTurn)
	if a.epoch != "" {
		id = a.epoch + "." + id
	}
	return id
}

// nextIndex picks the job that starts next in id's queue, or -1: the
// first one that isn't a held user prompt. Every path that starts queued
// work picks through it, so the pause can't be missed by one. The caller
// holds a.mu.
func (a *admission) nextIndex(id string) int {
	if a.lifetime.Err() != nil {
		return -1
	}
	uq := a.userQueues[id]
	paused, dialog := uq != nil && uq.paused, uq != nil && uq.dialogOpen
	return slices.IndexFunc(a.queues[id], func(job submission) bool {
		if a.heldByDrain(job) {
			return false
		}
		if !job.isUserPrompt() {
			return true
		}
		return !dialog && (!paused || job.pastPause)
	})
}

// takeNext removes the job nextIndex picks and claims id for it. It
// returns a nil owner when nothing can start. The caller holds a.mu.
func (a *admission) takeNext(id string) (submission, *submissionOwner) {
	i := a.nextIndex(id)
	if i < 0 {
		return submission{}, nil
	}
	job := a.queues[id][i]
	a.queues[id] = slices.Delete(a.queues[id], i, i+1)
	a.noteQueue(id)
	a.tidy(id)
	return job, a.claimFor(job, id)
}

// startable takes the next job to start on id and claims id for it, if
// the session is idle and unheld; otherwise it returns a nil owner. The
// caller holds a.mu and starts the job once it has unlocked.
func (a *admission) startable(id string) (submission, *submissionOwner) {
	if a.owners[id] != nil || a.held[id] > 0 {
		return submission{}, nil
	}
	return a.takeNext(id)
}

// reserve stops new runs from starting in each of ids at once, without
// waiting for runs in flight. The returned release lifts it and starts
// work that queued behind it.
func (a *admission) reserve(ids []string) (release func()) {
	a.mu.Lock()
	for _, id := range ids {
		a.held[id]++
	}
	a.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { a.unhold(ids) }) }
}

// hold stops new runs from starting in each of ids, then waits until none
// of them has a run in flight. Holds nest. The returned release lifts the
// hold and starts work that queued behind it.
func (a *admission) hold(ctx context.Context, ids []string) (release func(), err error) {
	release = a.reserve(ids)
	for {
		a.mu.Lock()
		busy := slices.ContainsFunc(ids, func(id string) bool { return a.owners[id] != nil })
		if !busy {
			a.mu.Unlock()
			return release, nil
		}
		if a.ownerGone == nil {
			a.ownerGone = make(chan struct{})
		}
		gone := a.ownerGone
		a.mu.Unlock()
		select {
		case <-gone:
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		}
	}
}

// releaseOwner removes the session's owner and wakes waiting holds. The
// caller must hold a.mu.
func (a *admission) releaseOwner(id string) {
	delete(a.owners, id)
	a.noteBusy(id, false)
	if a.ownerGone != nil {
		close(a.ownerGone)
		a.ownerGone = nil
	}
}

func (a *admission) unhold(ids []string) {
	type start struct {
		owner *submissionOwner
		job   submission
	}
	var starts []start
	a.mu.Lock()
	for _, id := range ids {
		if a.held[id]--; a.held[id] > 0 {
			continue
		}
		delete(a.held, id)
		if a.owners[id] != nil {
			continue
		}
		if job, owner := a.takeNext(id); owner != nil {
			starts = append(starts, start{owner: owner, job: job})
		}
	}
	a.mu.Unlock()
	a.flushNotes()
	for _, s := range starts {
		a.start(s.owner, s.job)
	}
}

func (a *admission) claimIdle(ctx context.Context, id string, check func() error) (*submissionOwner, error) {
	claimed, err := a.checkAndClaim(ctx, id)
	if err != nil {
		return nil, err
	}
	defer claimed()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.owners[id] != nil || a.held[id] > 0 || a.draining.Load() {
		return nil, ErrSessionBusy
	}
	if err := check(); err != nil {
		return nil, err
	}
	return a.claim(ctx, id), nil
}

// deferredCalls returns the tool calls sessionID's last turn deferred for
// a restart, if its next turn hasn't started.
func (a *admission) deferredCalls(sessionID string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.deferred[sessionID])
}

func (a *admission) execute(owner *submissionOwner, job submission) (result *fantasy.AgentResult, err error) {
	a.mu.Lock()
	owner.done = job.done
	owner.userTurn = job.isUserPrompt() || job.continuesUserTurn
	owner.continuesUserTurn = job.continuesUserTurn
	if job.turnID == "" {
		// A wake is claimed without a submission (claimIdle).
		job.turnID = a.newTurnID()
	}
	owner.turnID = job.turnID
	delete(a.deferred, owner.sessionID)
	a.noteTurn(TurnEvent{SessionID: owner.sessionID, TurnID: job.turnID, Started: true, Resumes: job.resumes})
	a.mu.Unlock()
	// Every claim is followed by an execute, so its change is told here,
	// with the queue change of a claim that took a queued job.
	a.flush()
	defer func() {
		a.mu.Lock()
		if a.owners[owner.sessionID] == owner {
			a.releaseOwner(owner.sessionID)
		}
		a.mu.Unlock()
		owner.cancel()
		a.flush()
	}()
	result, err = job.run(owner.ctx)
	a.reportUnwatched(owner, job, err)
	a.mu.Lock()
	var next *submissionOwner
	var queued submission
	if a.owners[owner.sessionID] == owner {
		a.releaseOwner(owner.sessionID)
		q := a.queues[owner.sessionID]
		i := slices.IndexFunc(q, func(job submission) bool { return job.continuation })
		if owner.continued && i >= 0 && a.held[owner.sessionID] > 0 {
			// A hold is waiting for this work to finish, which includes
			// its continuation; new submissions stay queued.
			queued = q[i]
			a.queues[owner.sessionID] = append(q[:i:i], q[i+1:]...)
			a.noteQueue(owner.sessionID)
			next = a.claimFor(queued, owner.sessionID)
		} else {
			a.holdAfterFailure(owner, err)
			if a.held[owner.sessionID] == 0 {
				queued, next = a.takeNext(owner.sessionID)
			}
		}
	}
	// Noted after the busy and queue changes of the run ending, so the
	// observer hears the turn finish once the session moved on.
	deferred := deferredToolCallIDs(err)
	if deferred != nil {
		if a.deferred == nil {
			a.deferred = map[string][]string{}
		}
		a.deferred[owner.sessionID] = deferred
	}
	a.noteTurn(TurnEvent{SessionID: owner.sessionID, TurnID: job.turnID, Err: err, DeferredToolCallIDs: deferred})
	done := owner.done
	owner.done = nil
	a.mu.Unlock()
	owner.cancel()
	a.flush()
	if done != nil {
		done <- submissionResult{result: result, err: err}
	}
	if err == nil && owner.onFinish != nil {
		owner.onFinish()
	}
	if next == nil {
		if err == nil && owner.onIdle != nil {
			owner.onIdle()
		}
		return result, err
	}
	next.unwatched = owner.unwatched
	if err == nil {
		return a.execute(next, queued)
	}
	if _, nextErr := a.execute(next, queued); nextErr != nil {
		err = errors.Join(err, nextErr)
	}
	return nil, err
}

// holdAfterFailure pauses the session's queued user prompts when the
// user's own turn (or its continuation) failed with prompts behind it, so
// they don't run on after something went wrong. A turn that failed during
// setup hands the session on, a cancelled one paused them already, and
// nothing but the user's own turn pauses them: the user can't see silent
// work or wakes, so their failure says nothing about the prompts. The
// caller holds a.mu.
func (a *admission) holdAfterFailure(owner *submissionOwner, err error) {
	if errors.Is(err, ErrRestarting) {
		return
	}
	failed := (err != nil && !owner.handoffOnError) || owner.ctx.Err() != nil
	if failed && !owner.cancelled && owner.userTurn {
		a.pause(owner.sessionID)
	}
}

// isAwaitedTurn reports whether a job is a turn its caller waits on, as
// opposed to the user's prompt or silent work.
func isAwaitedTurn(job submission) bool {
	return job.done != nil && !job.silent
}

func (a *admission) busy(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if id == "" {
		return len(a.owners) > 0
	}
	return a.owners[id] != nil
}

// cancelAwaited tells the submitters of dropped awaited jobs that their
// work was cancelled.
func cancelAwaited(dropped []submission) {
	for _, job := range dropped {
		if job.done != nil {
			job.done <- submissionResult{err: context.Canceled}
		}
	}
}

func (a *admission) cancelAll() {
	a.mu.Lock()
	var owners []*submissionOwner
	for _, owner := range a.owners {
		owners = append(owners, owner)
	}
	var dropped []submission
	var ids []string
	for id, q := range a.queues {
		dropped = append(dropped, q...)
		ids = append(ids, id)
	}
	for id := range a.userQueues {
		if _, ok := a.queues[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		a.noteQueue(id)
		a.noteDropped(id, DropCancelled, a.queues[id]...)
	}
	clear(a.queues)
	clear(a.userQueues)
	for _, owner := range owners {
		owner.cancel()
	}
	a.mu.Unlock()
	a.flushNotes()
	cancelAwaited(dropped)
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for a.busy("") {
		select {
		case <-timeout.C:
			return
		case <-tick.C:
		}
	}
}

// keepAllClaims keeps every claim until releaseKept, adopting first the
// claims this instance holds in the database but not here, as a process a
// restart exec'd does, since its instance ID carries over.
func (a *admission) keepAllClaims(ctx context.Context) error {
	a.mu.Lock()
	a.keepClaims = true
	a.mu.Unlock()
	if a.runners == nil {
		return nil
	}
	held, err := a.runners.Held(ctx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	for _, id := range held {
		a.claimed[id] = true
	}
	a.mu.Unlock()
	a.tellClaims()
	return nil
}

// releaseKept stops keeping claims and releases those of sessions left
// idle.
func (a *admission) releaseKept() {
	a.mu.Lock()
	a.keepClaims = false
	a.mu.Unlock()
	a.releaseIdle()
}
