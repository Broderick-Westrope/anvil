package app

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// jobWaker starts a turn for an idle session when its background jobs
// produce events. It runs a single goroutine fed by the job event
// store's Pending channel and OnIdle/presence triggers, so producers
// never block on it.
type jobWaker struct {
	store    *jobevents.Store
	sessions sessionGetter
	// enabled is set when the interactive TUI runs, so sessions can be
	// woken at all; finished background subagent results wake them.
	enabled atomic.Bool
	// shellWakes lets shell job events wake sessions too, as
	// options.background_jobs.wake_on_event says.
	shellWakes atomic.Bool
	closed     atomic.Bool
	// lifetime bounds every wake run and is canceled by close, so a wake
	// waiting for run admission (coordinator Pause) returns at shutdown.
	lifetime context.Context
	stop     context.CancelFunc
	// signal wakes the loop to drain triggered; capacity 1, non-blocking
	// sends, so triggers are coalesced but never lost.
	signal chan struct{}

	mu          sync.Mutex
	agent       wakeAgent
	presence    presenceSet
	host        *hostScope
	lapses      map[string]*lapseTimer // Re-checks for when a session's unfocused drafts stop blocking.
	triggered   map[string]bool
	inflight    map[string]bool // Sessions with a RunWake call in progress.
	recheck     map[string]bool // Triggered while in flight; re-checked when it returns.
	compactions map[string]*idleCompaction
	running     int           // Wake and compaction runs in flight.
	idle        chan struct{} // Closed when running drops to zero.

	now       func() time.Time
	afterFunc func(d time.Duration, f func()) timerStopper
}

type wakeAgent interface {
	RunWake(ctx context.Context, sessionID string, eligible func() bool) (*fantasy.AgentResult, error)
	HoldWake(ctx context.Context, sessionID string)
	// DeliverableNotices says which of the session's notices its current
	// branch may receive.
	DeliverableNotices(ctx context.Context, sessionID string) (jobevents.Deliverable, error)
	WakeAllowed(sessionID string, deliverable jobevents.Deliverable) bool
	// WakeLead wakes a chief's lead for its own job's notice, and reports
	// whether sessionID is a lead's, whose job notices only it handles.
	WakeLead(ctx context.Context, sessionID string) bool
	// CompactWhenIdle compacts the idle chief once it is due and returns
	// when to offer again. See agent.Coordinator.
	CompactWhenIdle(ctx context.Context, sessionID string, activeAt time.Time) (time.Time, error)
}

type sessionGetter interface {
	Get(ctx context.Context, id string) (session.Session, error)
}

func newJobWaker(store *jobevents.Store, sessions sessionGetter) *jobWaker {
	lifetime, stop := context.WithCancel(context.Background())
	return &jobWaker{
		store:       store,
		sessions:    sessions,
		lifetime:    lifetime,
		stop:        stop,
		signal:      make(chan struct{}, 1),
		presence:    newPresenceSet(),
		lapses:      make(map[string]*lapseTimer),
		triggered:   make(map[string]bool),
		inflight:    make(map[string]bool),
		recheck:     make(map[string]bool),
		compactions: make(map[string]*idleCompaction),
		now:         time.Now,
		afterFunc:   func(d time.Duration, f func()) timerStopper { return time.AfterFunc(d, f) },
	}
}

// setAgent sets the agent that runs wakes. Until it is set, no session
// is woken.
func (w *jobWaker) setAgent(a wakeAgent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.agent = a
}

// SetComposerState records, for the in-process TUI, whether the session
// is open and whether its composer has a draft or is navigating the
// branch tree.
func (w *jobWaker) SetComposerState(sessionID string, open, hasDraft, navigating bool) {
	w.SetClientPresence(LocalClientID, sessionID, Presence{Open: open, HasDraft: hasDraft, Navigating: navigating})
}

// trigger asks the loop to re-check sessionID ("" for every open
// session). It never blocks.
func (w *jobWaker) trigger(sessionID string) {
	w.mu.Lock()
	w.triggered[sessionID] = true
	w.mu.Unlock()
	select {
	case w.signal <- struct{}{}:
	default:
	}
}

// close stops all future wakes and cancels in-flight ones, including any
// still waiting to be admitted. Running wakes are also canceled by the
// agent's CancelAll.
func (w *jobWaker) close() {
	w.closed.Store(true)
	w.stop()
	w.stopLapses()
	w.stopCompactionTimers()
}

// wait blocks until in-flight wake and compaction runs return or ctx is
// done, and reports whether they all returned.
func (w *jobWaker) wait(ctx context.Context) bool {
	w.mu.Lock()
	if w.running == 0 {
		w.mu.Unlock()
		return true
	}
	idle := w.idle
	w.mu.Unlock()
	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}

// startRunLocked counts a run as in flight until endRun. w.mu must be
// held.
func (w *jobWaker) startRunLocked() {
	if w.running == 0 {
		w.idle = make(chan struct{})
	}
	w.running++
}

func (w *jobWaker) endRun() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running--
	if w.running == 0 {
		close(w.idle)
	}
}

// run is the single loop that decides which sessions to wake.
func (w *jobWaker) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.store.Pending():
			w.checkAll(ctx)
		case <-w.signal:
			w.mu.Lock()
			ids := w.triggered
			w.triggered = make(map[string]bool)
			w.mu.Unlock()
			if ids[""] {
				w.checkAll(ctx)
				continue
			}
			for id := range ids {
				w.check(ctx, id)
			}
		}
	}
}

type hostScope struct {
	dir   string
	chief func() string
}

func (h *hostScope) runs(sess session.Session) bool {
	if chief := h.chief(); chief != "" {
		return sess.ID == chief
	}
	return sess.InDir(h.dir)
}

func (w *jobWaker) enableHostWakes(dir string, chief func() string) {
	w.mu.Lock()
	w.host = &hostScope{dir: filepath.Clean(dir), chief: chief}
	w.mu.Unlock()
	w.trigger("")
}

func (w *jobWaker) chief() string {
	w.mu.Lock()
	host := w.host
	w.mu.Unlock()
	if host == nil {
		return ""
	}
	return host.chief()
}

func (w *jobWaker) hasWakingWork(ctx context.Context) bool {
	w.mu.Lock()
	host := w.host
	wakeAgent := w.agent
	w.mu.Unlock()
	if host == nil || wakeAgent == nil {
		return false
	}
	for _, id := range w.store.OwnNoticeSessions() {
		sess, err := w.sessions.Get(ctx, id)
		if err != nil || !sess.Conversational() || !host.runs(sess) {
			continue
		}
		if deliverable, ok := w.wakingNotice(ctx, wakeAgent, id, true); ok && wakeAgent.WakeAllowed(id, deliverable) {
			return true
		}
	}
	return false
}

func (w *jobWaker) checkAll(ctx context.Context) {
	w.mu.Lock()
	ids := make(map[string]bool, len(w.presence.views))
	for id := range w.presence.views {
		ids[id] = true
	}
	host := w.host
	w.mu.Unlock()
	if host != nil {
		for _, id := range w.store.OwnNoticeSessions() {
			ids[id] = true
		}
		if chief := host.chief(); chief != "" {
			ids[chief] = true
		}
	}
	for id := range ids {
		w.check(ctx, id)
	}
	for _, id := range w.store.PendingEventSessions() {
		if !ids[id] {
			w.handledAsLead(ctx, id)
		}
	}
}

func (w *jobWaker) handledAsLead(ctx context.Context, sessionID string) bool {
	if !w.enabled.Load() || w.closed.Load() || !w.store.HasPending(sessionID, nil) {
		return false
	}
	w.mu.Lock()
	wakeAgent := w.agent
	w.mu.Unlock()
	return wakeAgent != nil && wakeAgent.WakeLead(ctx, sessionID)
}

// eligible reports whether the session may be woken right now, from the
// clients' point of view.
func (w *jobWaker) eligible(sessionID string) bool {
	if !w.enabled.Load() || w.closed.Load() {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.wakeableLocked(w.presence.state(sessionID, w.now()))
}

func (w *jobWaker) wakeableLocked(st sessionPresence) bool {
	if st.open {
		return !st.blocked
	}
	return w.host != nil && !st.left
}

func (w *jobWaker) wakingNotice(ctx context.Context, runner wakeAgent, sessionID string, own bool) (jobevents.Deliverable, bool) {
	if w.store.Holding(sessionID) {
		// Nothing can be delivered yet; completing the result signals.
		return nil, false
	}
	if !w.store.HasNotices(sessionID) {
		return nil, false
	}
	deliverable, err := runner.DeliverableNotices(ctx, sessionID)
	if err != nil {
		slog.Debug("Failed to find which background notices a session's branch may receive", "session_id", sessionID, "error", err)
		return nil, false
	}
	hasPending := w.store.HasPending
	if own {
		hasPending = w.store.HasOwnPending
	}
	return deliverable, w.store.HasWakingResult(sessionID, deliverable) || (w.shellWakes.Load() && hasPending(sessionID, deliverable))
}

// heldByComposer tells the agent when a client's composer on open
// sessionID, by a draft or branch navigation, holds its wake before
// RunWake can.
func (w *jobWaker) heldByComposer(ctx context.Context, sessionID string) {
	if !w.enabled.Load() || w.closed.Load() {
		return
	}
	w.mu.Lock()
	st := w.presence.state(sessionID, w.now())
	wakeAgent := w.agent
	w.mu.Unlock()
	if st.blocked && wakeAgent != nil {
		wakeAgent.HoldWake(ctx, sessionID)
	}
}

func (w *jobWaker) check(ctx context.Context, sessionID string) {
	if w.handledAsLead(ctx, sessionID) {
		return
	}
	if !w.eligible(sessionID) {
		w.heldByComposer(ctx, sessionID)
		return
	}
	w.mu.Lock()
	wakeAgent := w.agent
	if wakeAgent == nil {
		w.mu.Unlock()
		return
	}
	if w.inflight[sessionID] {
		w.recheck[sessionID] = true
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()

	sess, err := w.sessions.Get(ctx, sessionID)
	if err != nil {
		slog.Debug("Failed to load session for job wake", "session_id", sessionID, "error", err)
		return
	}
	if !sess.Conversational() {
		return
	}
	w.mu.Lock()
	unviewed := len(w.presence.views[sessionID]) == 0
	host := w.host
	w.mu.Unlock()
	if unviewed && (host == nil || !host.runs(sess)) {
		return
	}
	deliverable, waking := w.wakingNotice(ctx, wakeAgent, sessionID, unviewed)
	if !waking || !wakeAgent.WakeAllowed(sessionID, deliverable) {
		w.offerCompaction(ctx, wakeAgent, sessionID)
	}
	if !waking {
		return
	}

	w.mu.Lock()
	if w.closed.Load() {
		w.mu.Unlock()
		return
	}
	if w.inflight[sessionID] {
		w.recheck[sessionID] = true
		w.mu.Unlock()
		return
	}
	w.inflight[sessionID] = true
	w.startRunLocked()
	w.mu.Unlock()

	go func() {
		defer w.endRun()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(w.lifetime, cancel)()
		_, err := wakeAgent.RunWake(ctx, sessionID, func() bool { return w.eligible(sessionID) })
		if err != nil && !errors.Is(err, agent.ErrSessionBusy) && !errors.Is(err, agent.ErrWrongHost) &&
			!errors.Is(err, agent.ErrWakeNotAllowed) && !errors.Is(err, context.Canceled) {
			slog.Error("Failed to wake session for background job events", "session_id", sessionID, "error", err)
		}

		w.mu.Lock()
		delete(w.inflight, sessionID)
		again := w.recheck[sessionID]
		delete(w.recheck, sessionID)
		w.mu.Unlock()
		if again {
			w.trigger(sessionID)
		}
	}()
}
