package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Broderick-Westrope/anvil/internal/message"
)

var (
	// errSubagentRunning rejects a resume of a subagent whose child session
	// is already leased by another task call.
	errSubagentRunning = errors.New("subagent is running")
	// errSteerRejected rejects a steer that arrives after the call started
	// building its final result, or when no call is running.
	errSteerRejected = errors.New("subagent is no longer accepting messages")
	// errSubagentInterrupted is the cause of an attempt cancelled by
	// interrupt+steer; the call continues with the human's message.
	errSubagentInterrupted = errors.New("interrupted by user")
	// errCancelledByHuman is the cause of a call cancelled from the
	// drilled-in subagent view.
	errCancelledByHuman = errors.New("cancelled by human")
	// ErrSteerDelivered refuses removing or taking back a queued message
	// the subagent has already read, or is reading.
	ErrSteerDelivered = errors.New("already delivered")
	// ErrSteerReadOnly refuses removing or taking back a message the user
	// didn't send as a steer, such as the chief's follow-up.
	ErrSteerReadOnly = errors.New("only your own messages can be removed")
)

// SteerSource says who queued a message for a running subagent.
type SteerSource string

const (
	SteerFromUser       SteerSource = "user"
	SteerFromChief      SteerSource = "chief"
	SteerFromUserAnswer SteerSource = "user answer"
)

// PendingSteer is a message queued for a running subagent's next step.
type PendingSteer struct {
	// ID names the message while it's queued.
	ID   string
	Text string
	From SteerSource
	// Interrupt marks a user steer that cut off the current attempt.
	Interrupt bool
	// QuestionID is the lead question a follow-up answers or dismisses,
	// or 0.
	QuestionID int64
}

// queuedInjection is an injection waiting in a lease, with its ID.
type queuedInjection struct {
	id   string
	from SteerSource
	inj  message.InjectionContent
	// client is the anvil serve client a steer came from, LocalClient
	// for this process's own TUI; only it may take the steer back.
	client string
	// toChief marks a steer lead.message sent: unread, it goes to the
	// lead's chief rather than back to a client that may not be watching.
	toChief bool
	// untyped marks a steer the user didn't type, such as a review.
	untyped bool
}

// steerSender is who sent a steer, and where it goes if never read.
type steerSender struct {
	client  string
	toChief bool
	untyped bool
}

// steerSeq numbers queued messages across calls, so an ID never names a
// later call's message.
var steerSeq atomic.Int64

func newQueuedInjection(inj message.InjectionContent, from SteerSource) queuedInjection {
	return queuedInjection{id: fmt.Sprintf("s%d", steerSeq.Add(1)), from: from, inj: inj}
}

func injectionsOf(queued []queuedInjection) []message.InjectionContent {
	var injections []message.InjectionContent
	for _, q := range queued {
		injections = append(injections, q.inj)
	}
	return injections
}

// subagentLeases holds the lease of every child session a task call is
// running in, so no two calls ever run in one child at once.
type subagentLeases struct {
	mu      sync.Mutex
	byChild map[string]*subagentLease
}

// acquire leases childID, a child of parentID, to callID, or fails with
// errSubagentRunning when another call holds it. cancelCall ends the whole
// call.
func (l *subagentLeases) acquire(childID, parentID, callID string, cancelCall context.CancelCauseFunc) (*subagentLease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byChild[childID] != nil {
		return nil, errSubagentRunning
	}
	if l.byChild == nil {
		l.byChild = make(map[string]*subagentLease)
	}
	lease := &subagentLease{childID: childID, parentID: parentID, callID: callID, cancelCall: cancelCall, wake: make(chan struct{}, 1), done: make(chan struct{})}
	l.byChild[childID] = lease
	return lease, nil
}

func (l *subagentLeases) release(lease *subagentLease) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byChild[lease.childID] == lease {
		delete(l.byChild, lease.childID)
		close(lease.done)
	}
}

// parentOf returns the session a running child works for, or "" when no
// call is running in sessionID.
func (l *subagentLeases) parentOf(sessionID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lease := l.byChild[sessionID]; lease != nil {
		return lease.parentID
	}
	return ""
}

// get returns the lease on childID, or nil when no call is running there.
func (l *subagentLeases) get(childID string) *subagentLease {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byChild[childID]
}

// subagentLease is one task call's hold on its child session. It carries
// the human's steers until they're delivered, and the cancel functions of
// the call and of its current attempt.
type subagentLease struct {
	childID, callID string
	// parentID is the session the child works for.
	parentID   string
	cancelCall context.CancelCauseFunc
	// wake is signalled by an interrupt, so a call waiting out a retry
	// backoff continues straight away.
	wake chan struct{}
	// done is closed when the lease is released.
	done chan struct{}
	// onSteersDelivered, when set, hears the user's steers once they're
	// persisted into the child, never under mu.
	onSteersDelivered func(steers []message.InjectionContent)
	closeLead         bool
	lastQuestion      int64

	mu            sync.Mutex
	cancelAttempt context.CancelCauseFunc
	pending       []queuedInjection
	// claimed are the injections taken for delivery and not yet delivered
	// or restored, so a restored one keeps its ID.
	claimed []queuedInjection
	// delivered are the injections persisted into the child during the
	// call, in order, for the result's summary.
	delivered []message.InjectionContent
	// userInput is set once a message or answer from the user is
	// delivered.
	userInput  bool
	finalising bool
}

// recordDelivered notes injections persisted into the child.
func (l *subagentLease) recordDelivered(injections ...message.InjectionContent) {
	l.mu.Lock()
	l.delivered = append(l.delivered, injections...)
	var steers []message.InjectionContent
	for _, inj := range injections {
		q := l.unclaim(inj)
		if inj.Source == message.InjectionSourceHuman {
			steers = append(steers, inj)
		}
		if q.from == SteerFromUser || q.from == SteerFromUserAnswer {
			l.userInput = true
		}
	}
	l.mu.Unlock()
	if len(steers) > 0 && l.onSteersDelivered != nil {
		l.onSteersDelivered(steers)
	}
}

// unclaim removes inj from the claimed injections and returns it, or a new
// entry when it wasn't claimed. The caller holds l.mu.
func (l *subagentLease) unclaim(inj message.InjectionContent) queuedInjection {
	i := slices.IndexFunc(l.claimed, func(q queuedInjection) bool { return q.inj == inj })
	if i < 0 {
		from := SteerFromChief
		if inj.Source == message.InjectionSourceHuman {
			from = SteerFromUser
		}
		return newQueuedInjection(inj, from)
	}
	q := l.claimed[i]
	l.claimed = slices.Delete(l.claimed, i, i+1)
	return q
}

// take claims every pending injection for delivery. The caller holds
// l.mu.
func (l *subagentLease) take() []message.InjectionContent {
	taken := l.pending
	l.pending = nil
	l.claimed = append(l.claimed, taken...)
	return injectionsOf(taken)
}

// tookUserInput says whether the call delivered a message or answer from
// the user.
func (l *subagentLease) tookUserInput() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.userInput
}

// deliveredInjections returns the injections persisted during the call.
func (l *subagentLease) deliveredInjections() []message.InjectionContent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.delivered)
}

// beginAttempt returns the context of a new attempt within the call, and
// the function that releases it once the attempt ends. It clears any wake
// left by an interrupt of the previous attempt, so the next backoff isn't
// cut short by it.
func (l *subagentLease) beginAttempt(callCtx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(callCtx)
	l.mu.Lock()
	select {
	case <-l.wake:
	default:
	}
	l.cancelAttempt = cancel
	l.mu.Unlock()
	return ctx, func() {
		l.mu.Lock()
		l.cancelAttempt = nil
		l.mu.Unlock()
		cancel(nil)
	}
}

// steer queues a human message for the subagent. With interrupt, it also
// cancels the current attempt so the call continues with the message. It
// fails with errSteerRejected once the call is finalising.
func (l *subagentLease) steer(text string, interrupt bool, sender steerSender) error {
	kind := message.InjectionKindSteer
	if interrupt {
		kind = message.InjectionKindInterruptSteer
	}
	l.mu.Lock()
	if l.finalising {
		l.mu.Unlock()
		return errSteerRejected
	}
	q := newQueuedInjection(message.InjectionContent{
		Source: message.InjectionSourceHuman, Kind: kind, Text: text, CallID: l.callID,
	}, SteerFromUser)
	q.client = sender.client
	q.toChief = sender.toChief
	q.untyped = sender.untyped
	l.pending = append(l.pending, q)
	defer l.mu.Unlock()
	if !interrupt {
		return nil
	}
	// Under the lock, so the attempt this cancels is the one running now.
	// Between attempts there's none to cancel; the wake ends a retry
	// backoff instead, and the next attempt delivers the steer first.
	if l.cancelAttempt != nil {
		l.cancelAttempt(errSubagentInterrupted)
		return nil
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return nil
}

// followUp queues the orchestrator's message for the subagent, delivered
// at its next step like a steer. It fails with errSteerRejected once the
// call is finalising.
func (l *subagentLease) followUp(text string) error {
	return l.followUpAnswer(text, questionDelivery{}, SteerFromChief)
}

// followUpAnswer is followUp for a message from from that delivers q, an
// answer to or dismissal of a lead question, or none when q is zero.
func (l *subagentLease) followUpAnswer(text string, q questionDelivery, from SteerSource) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finalising {
		return errSteerRejected
	}
	l.pending = append(l.pending, newQueuedInjection(message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: text, CallID: l.callID,
		QuestionID: q.id, QuestionSentAt: q.sentAt, Dismissed: q.dismissed,
		ByUser: from == SteerFromUserAnswer, Answer: q.answer,
	}, from))
	return nil
}

// cancel ends the whole call, recording cause, unless the call has
// started building its final result. It reports whether it did, so a
// cancel and a successful finish never both win.
func (l *subagentLease) cancel(cause error) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finalising {
		return false
	}
	l.cancelCall(cause)
	return true
}

// takePending claims every pending steer for delivery. A caller that
// fails to deliver them must restore them.
func (l *subagentLease) takePending() []message.InjectionContent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.take()
}

// restore returns claimed steers that couldn't be delivered, ahead of any
// that arrived since.
func (l *subagentLease) restore(claimed []message.InjectionContent) {
	if len(claimed) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	restored := make([]queuedInjection, 0, len(claimed))
	for _, inj := range claimed {
		restored = append(restored, l.unclaim(inj))
	}
	l.pending = append(restored, l.pending...)
}

// finaliseOrTake is called when an attempt succeeds. It returns the steers
// still pending, which the call must deliver in another turn; when there
// are none it marks the call finalising, so later steers are rejected
// rather than lost.
func (l *subagentLease) finaliseOrTake() []message.InjectionContent {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.pending) > 0 {
		return l.take()
	}
	l.finalising = true
	return nil
}

// finalise marks the call finalising and returns the messages it never
// delivered: steers go back to whoever sent them.
func (l *subagentLease) finalise() []queuedInjection {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.finalising = true
	undelivered := l.pending
	l.pending = nil
	return undelivered
}

// queued lists the messages not yet taken for delivery: the user's steers
// and the follow-ups.
func (l *subagentLease) queued() []PendingSteer {
	l.mu.Lock()
	defer l.mu.Unlock()
	var steers []PendingSteer
	for _, q := range l.pending {
		steers = append(steers, PendingSteer{
			ID: q.id, Text: q.inj.Text, From: q.from, QuestionID: q.inj.QuestionID,
			Interrupt: q.inj.Kind == message.InjectionKindInterruptSteer,
		})
	}
	return steers
}

// takeBack removes the user's steer id before delivery and returns its
// text.
func (l *subagentLease) takeBack(id, client string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.pending, func(q queuedInjection) bool { return q.id == id })
	switch {
	case i < 0:
		return "", ErrSteerDelivered
	case l.pending[i].from != SteerFromUser, l.pending[i].client != client:
		return "", ErrSteerReadOnly
	}
	text := l.pending[i].inj.Text
	l.pending = slices.Delete(l.pending, i, i+1)
	return text, nil
}

func (l *subagentLeases) calls() []RunningCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []RunningCall
	for _, lease := range l.byChild {
		out = append(out, RunningCall{CallID: lease.callID, ChildSessionID: lease.childID, ParentSessionID: lease.parentID})
	}
	slices.SortFunc(out, func(a, b RunningCall) int { return strings.Compare(a.ChildSessionID, b.ChildSessionID) })
	return out
}
