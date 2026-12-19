// Package remote implements workspace.Workspace over the anvil serve
// contract, so the TUI can run attached to another Anvil process. It
// rebuilds the event types the TUI already handles from the event stream,
// keeps the live state the TUI reads while drawing in a local store, and
// turns commands into calls.
package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// readYourWritesTimeout bounds how long a call waits for its own effects
// to arrive on the stream before returning anyway.
const readYourWritesTimeout = 2 * time.Second

// Workspace is a workspace.Workspace backed by a listening Anvil process.
type Workspace struct {
	c     *apiclient.Client
	info  api.Info
	store *config.ConfigStore
	// streaming is set once Stream runs: until then no write's effects can
	// reach this client, so a write doesn't wait for them.
	streaming atomic.Bool

	mu sync.Mutex
	// applied is the last sequence number the stream applied in
	// appliedEpoch, the journal epoch of the host it's on. retired are the
	// epochs it has left, whose events can no longer arrive.
	applied      uint64
	appliedEpoch string
	retired      map[string]bool
	appliedCh    chan struct{}
	busy         map[string]bool
	steps        map[string]string
	deferred     map[string][]string
	live         liveState
	// takenSteers are the returned steers handed to the TUI whose ack the
	// server hasn't yet reflected.
	takenSteers   map[string]struct{}
	queues        map[string]api.Queue
	modes         api.Modes
	pending       []permission.PendingPermission
	transcript    *apiclient.Transcript
	turns         map[string]chan error
	finished      map[string]error
	finishedOrder []string

	cfg       configState
	cmds      commandsCache
	held      heldState
	claims    claims
	deadlines deadlines
	wait      func(ctx context.Context, d time.Duration) error
	locate    func(ctx context.Context) (string, error)
}

// Attach connects to the instance described by info through c. store is
// a config store for the same working directory, read on this host: the
// contract has no config projection yet, so the attached TUI reads config
// from disk like the server does.
func Attach(ctx context.Context, c *apiclient.Client, store *config.ConfigStore) (*Workspace, error) {
	info, err := c.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("attach: %w", err)
	}
	if info.Protocol != api.Protocol {
		return nil, fmt.Errorf("attach: server speaks protocol %d, this binary %d", info.Protocol, api.Protocol)
	}
	w := &Workspace{
		c:           c,
		info:        info,
		store:       store,
		appliedCh:   make(chan struct{}),
		retired:     map[string]bool{},
		busy:        map[string]bool{},
		steps:       map[string]string{},
		deferred:    map[string][]string{},
		queues:      map[string]api.Queue{},
		transcript:  apiclient.NewTranscript(nil),
		turns:       map[string]chan error{},
		held:        heldState{editHolds: map[string]string{}, dialogHolds: map[string]string{}},
		live:        newLiveState(),
		takenSteers: map[string]struct{}{},
		deadlines:   defaultDeadlines,
		wait:        sleep,
	}
	var modes api.Modes
	if _, err := c.Call(ctx, "modes.get", nil, &modes); err == nil {
		w.modes = modes
	}
	if _, err := c.Call(ctx, "instance.get", nil, &w.live.instance); err != nil {
		return nil, fmt.Errorf("attach: %w", err)
	}
	return w, nil
}

func (w *Workspace) Info() api.Info {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.info
}

// deadlines bound the calls the TUI makes, mostly from Update, so a stuck
// server can't freeze it.
type deadlines struct {
	read time.Duration
	// write allows for a write that rebuilds an agent.
	write time.Duration
	// agent allows for a write that waits on an agent's model call, such as
	// a compaction queued behind a running turn.
	agent time.Duration
	// mcpConnect allows for a write that connects an MCP server. The server
	// gives each attempt the server's connect timeout (10s by default, 30s
	// for OAuth, or as configured) plus a 5s auth probe, retries a transient
	// failure once, then lists the server's tools and prompts.
	mcpConnect time.Duration
}

var defaultDeadlines = deadlines{
	read:       5 * time.Second,
	write:      30 * time.Second,
	agent:      10 * time.Minute,
	mcpConnect: 5 * time.Minute,
}

// promptMargin is how much longer than the server's own 30s bound an MCP
// prompt fetch waits, so the server's error is the one the user sees.
const promptMargin = 5 * time.Second

// withDefaultDeadline gives ctx a deadline d away unless it has one.
func withDefaultDeadline(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// call makes a write and waits until the stream has applied its cursor,
// bounded by readYourWritesTimeout. A ctx with no deadline gets the write
// deadline.
func (w *Workspace) call(ctx context.Context, method string, params, result any) error {
	ctx, cancel := withDefaultDeadline(ctx, w.deadlines.write)
	defer cancel()
	seq, err := w.c.Call(ctx, method, params, result)
	if seq != "" {
		w.waitApplied(seq)
	}
	return err
}

// read makes a read with the read deadline.
func (w *Workspace) read(method string, params, result any) error {
	return w.callWithin(w.deadlines.read, method, params, result)
}

// callWithin makes a call that may take up to timeout without waiting for
// its effects on the stream.
func (w *Workspace) callWithin(timeout time.Duration, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := w.c.Call(ctx, method, params, result)
	return err
}

func (w *Workspace) waitApplied(cursor string) {
	if !w.streaming.Load() {
		return
	}
	epoch, target := splitCursor(cursor)
	deadline := time.NewTimer(readYourWritesTimeout)
	defer deadline.Stop()
	for {
		w.mu.Lock()
		done := w.retired[epoch] || (epoch == w.appliedEpoch && w.applied >= target)
		ch := w.appliedCh
		w.mu.Unlock()
		if done {
			return
		}
		select {
		case <-ch:
		case <-deadline.C:
			return
		}
	}
}

// splitCursor splits a journal cursor, "<epoch>.<seq>", into its parts.
func splitCursor(cursor string) (epoch string, seq uint64) {
	for i := len(cursor) - 1; i >= 0; i-- {
		if cursor[i] == '.' {
			for _, r := range cursor[i+1:] {
				seq = seq*10 + uint64(r-'0')
			}
			return cursor[:i], seq
		}
	}
	return "", 0
}

func (w *Workspace) markApplied(cursor string) {
	epoch, seq := splitCursor(cursor)
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case epoch != w.appliedEpoch:
		if w.appliedEpoch != "" {
			w.retired[w.appliedEpoch] = true
		}
		w.appliedEpoch = epoch
		w.applied = seq
	case seq > w.applied:
		w.applied = seq
	default:
		return
	}
	close(w.appliedCh)
	w.appliedCh = make(chan struct{})
}

// Subscribe streams events into program until the program ends,
// reconnecting with the last cursor when the stream drops.
func (w *Workspace) Subscribe(program *tea.Program) {
	_ = w.Stream(context.Background(), program.Send)
}

// Stream applies the event stream to the store and hands each TUI message
// it becomes to send, until ctx ends. When the stream drops it tells the
// TUI, finds the host again through the locator, and reconnects with the
// last cursor, backing off between tries.
func (w *Workspace) Stream(ctx context.Context, send func(tea.Msg)) error {
	w.streaming.Store(true)
	since := ""
	lost := false
	unreachable := false
	retry := firstRetry
	for {
		err := w.c.Events(ctx, []string{api.ScopeGlobal, api.ScopeProject, api.ScopeSessionPrefix + "*"}, since, func(ev api.Event) error {
			if lost {
				lost = false
				unreachable = false
				retry = firstRetry
				w.reclaim()
				send(HostConnection{State: HostReconnected})
			}
			since = ev.Seq
			msgs := w.apply(ctx, ev)
			// Marked applied before the TUI hears of it: a call the TUI
			// makes from Update waits for its cursor, and send blocks
			// until Update is free.
			w.markApplied(ev.Seq)
			for _, msg := range msgs {
				send(msg)
			}
			return nil
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !lost {
			lost = true
			slog.Warn("Attached event stream ended; reconnecting", "error", err)
			send(HostConnection{State: HostLost})
		}
		for {
			if err := w.wait(ctx, retry); err != nil {
				return err
			}
			retry = min(2*retry, maxRetry)
			if unreachable {
				retry = slowRetry
			}
			err := w.relocate(ctx)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			send(HostConnection{State: HostUnreachable, Err: err})
			unreachable = true
			retry = slowRetry
		}
	}
}

// apply updates the store from one event and returns the TUI messages it
// becomes: the same pubsub events the in-process workspace sends.
func (w *Workspace) apply(ctx context.Context, ev api.Event) []tea.Msg {
	switch ev.Type {
	case api.EventSnapshot:
		news := w.applySnapshot(ev)
		// The TUI read MCP and LSP state when it started, before any
		// snapshot; tell it to read them again.
		return append([]tea.Msg{mcpStateChanged(""), pubsub.Event[app.LSPEvent]{Type: pubsub.UpdatedEvent}}, news...)
	case api.EventResync:
		// The snapshot that follows replaces the store's state.
		return nil
	case api.EventMessageCreated, api.EventMessageUpdated, api.EventMessageDeleted, api.EventMessageAppend:
		return w.applyMessage(ctx, ev)
	case api.EventSessionCreated, api.EventSessionUpdated, api.EventSessionDeleted:
		var s api.Session
		if json.Unmarshal(ev.Data, &s) != nil {
			return nil
		}
		return []tea.Msg{pubsub.Event[session.Session]{Type: eventType(ev.Type), Payload: apiconv.FromSession(s)}}
	case api.EventSessionBusy:
		var b api.SessionBusy
		if json.Unmarshal(ev.Data, &b) != nil {
			return nil
		}
		w.mu.Lock()
		w.setBusy(b)
		w.mu.Unlock()
		return []tea.Msg{pubsub.Event[agent.SessionBusyChanged]{Type: pubsub.UpdatedEvent, Payload: agent.SessionBusyChanged{SessionID: b.SessionID, Busy: b.Busy}, MustDeliver: true}}
	case api.EventQueueChanged:
		var q api.Queue
		if json.Unmarshal(ev.Data, &q) != nil {
			return nil
		}
		w.mu.Lock()
		w.queues[q.SessionID] = q
		w.mu.Unlock()
		return nil
	case api.EventModesChanged:
		var m api.Modes
		if json.Unmarshal(ev.Data, &m) != nil {
			return nil
		}
		w.mu.Lock()
		w.modes = m
		w.mu.Unlock()
		return nil
	case api.EventPermissionRequested, api.EventPermissionReviewed:
		var p api.PermissionRequest
		if json.Unmarshal(ev.Data, &p) != nil {
			return nil
		}
		typ, ok := w.trackPrompt(ev.Type, p)
		if !ok {
			return nil
		}
		return []tea.Msg{pubsub.Event[permission.PermissionRequest]{Type: typ, Payload: fromPermissionRequest(p)}}
	case api.EventPermissionResolved:
		var r api.PermissionResolved
		if json.Unmarshal(ev.Data, &r) != nil {
			return nil
		}
		w.mu.Lock()
		w.pending = slices.DeleteFunc(w.pending, func(p permission.PendingPermission) bool {
			return p.ID == r.RequestID || p.ToolCallID == r.ToolCallID
		})
		w.mu.Unlock()
		return []tea.Msg{pubsub.Event[permission.PermissionNotification]{Type: pubsub.CreatedEvent, Payload: permission.PermissionNotification{
			ToolCallID: r.ToolCallID, RequestID: r.RequestID, Reason: r.Reason,
			Granted: r.Outcome == api.PermissionGranted, Denied: r.Outcome == api.PermissionDenied,
			Deferred: r.Outcome == api.PermissionDeferred,
		}}}
	case api.EventConfigChanged:
		return w.applyConfig(ev)
	case api.EventTurnFinished:
		var f api.TurnFinished
		if json.Unmarshal(ev.Data, &f) != nil {
			return nil
		}
		w.finishTurn(f.TurnID, turnError(f))
		return nil
	case api.EventQueueItemDropped:
		var d api.QueueItemDropped
		if json.Unmarshal(ev.Data, &d) == nil {
			w.finishTurn(d.TurnID, nil)
		}
		return nil
	}
	wasDraining := w.draining()
	if msgs, ok := w.applyLive(ev); ok {
		if wasDraining && !w.draining() {
			msgs = append(msgs, HostRestarted{})
		}
		return msgs
	}
	return w.applyOther(ev)
}

func (w *Workspace) draining() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.instance.Draining
}

func turnError(f api.TurnFinished) error {
	if f.Outcome == api.OutcomeRestarting {
		return workspace.ErrRestarting
	}
	if f.Error == "" {
		return nil
	}
	return apiconv.FromError(&api.Error{Reason: f.Reason, Message: f.Error})
}

func eventType(t string) pubsub.EventType {
	switch t {
	case api.EventSessionCreated, api.EventMessageCreated:
		return pubsub.CreatedEvent
	case api.EventSessionDeleted, api.EventMessageDeleted:
		return pubsub.DeletedEvent
	}
	return pubsub.UpdatedEvent
}

func (w *Workspace) applySnapshot(ev api.Event) []tea.Msg {
	var snap api.Snapshot
	if json.Unmarshal(ev.Data, &snap) != nil {
		return nil
	}
	for _, s := range snap.Scopes {
		if s.Config != nil {
			w.setConfig(*s.Config)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, allSessions := snap.Scopes[api.ScopeSessionPrefix+"*"]
	news, newEpoch := w.followEpoch(snap)
	if !newEpoch && allSessions {
		w.settleTurns(snap, nil)
	}
	if allSessions {
		// After a resync, sessions that stopped or whose queue changed
		// while the stream was away aren't in the snapshot to say so.
		clear(w.busy)
		clear(w.steps)
		clear(w.deferred)
		clear(w.queues)
	}
	for scope, s := range snap.Scopes {
		if s.Modes != nil {
			w.modes = *s.Modes
		}
		if scope == api.ScopeGlobal {
			news = append(news, w.reconcilePrompts(s)...)
		}
		if s.Queue != nil {
			w.queues[s.Queue.SessionID] = *s.Queue
		}
		if s.BusyState != nil {
			w.setBusy(*s.BusyState)
		}
		w.live.applySnapshot(scope, s)
		for _, b := range s.BusyStates {
			w.setBusy(b)
		}
	}
	w.forgetAckedSteers()
	return append(news, w.live.updateNews(w.info.Version)...)
}

// reconcilePrompts replaces the pending prompts with the snapshot's and
// returns the events that open the new ones and close the ones gone, since
// a snapshot stands in for the events the stream missed.
func (w *Workspace) reconcilePrompts(s api.ScopeSnapshot) []tea.Msg {
	before := w.pending
	w.pending = nil
	held := s.PendingPermissions
	if s.PendingPermission != nil {
		held = append([]api.PermissionRequest{*s.PendingPermission}, held...)
	}
	var msgs []tea.Msg
	for _, p := range held {
		if !w.addressed(p.Audience) {
			continue
		}
		if !hasPending(w.pending, p.ID) && !hasPending(before, p.ID) {
			msgs = append(msgs, pubsub.Event[permission.PermissionRequest]{Type: pubsub.CreatedEvent, Payload: fromPermissionRequest(p)})
		}
		w.addPending(p)
	}
	for _, q := range before {
		if !hasPending(w.pending, q.ID) {
			gone := permission.PermissionRequest{ID: q.ID, SessionID: q.SessionID, ToolCallID: q.ToolCallID, ToolName: q.ToolName}
			msgs = append(msgs, pubsub.Event[permission.PermissionRequest]{Type: pubsub.DeletedEvent, Payload: gone})
		}
	}
	return msgs
}

func hasPending(pending []permission.PendingPermission, id string) bool {
	return slices.ContainsFunc(pending, func(q permission.PendingPermission) bool { return q.ID == id })
}

func (w *Workspace) followEpoch(snap api.Snapshot) (news []tea.Msg, newEpoch bool) {
	g := snap.Scopes[api.ScopeGlobal]
	if g.Info == nil || g.Info.Epoch == w.info.Epoch {
		return nil, false
	}
	if w.info.BuildID != "" && g.Info.BuildID != w.info.BuildID {
		news = append(news, HostRebuilt{BuildID: g.Info.BuildID})
	}
	w.info = *g.Info
	w.settleTurns(snap, workspace.ErrRestarting)
	return append(news, HostRestarted{}), true
}

func (w *Workspace) setBusy(b api.SessionBusy) {
	w.busy[b.SessionID] = b.Busy
	w.steps[b.SessionID] = b.RunningStepMessageID
	w.deferred[b.SessionID] = b.DeferredToolCallIDs
}

func (w *Workspace) addressed(a api.Audience) bool {
	return a.All || len(a.ClientIDs) == 0 || slices.Contains(a.ClientIDs, w.c.ID)
}

func (w *Workspace) trackPrompt(evType string, p api.PermissionRequest) (typ pubsub.EventType, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	known := hasPending(w.pending, p.ID)
	if !w.addressed(p.Audience) {
		w.pending = slices.DeleteFunc(w.pending, func(q permission.PendingPermission) bool { return q.ID == p.ID })
		return pubsub.DeletedEvent, known
	}
	w.addPending(p)
	if evType == api.EventPermissionReviewed && known {
		return pubsub.UpdatedEvent, true
	}
	return pubsub.CreatedEvent, true
}

func (w *Workspace) addPending(p api.PermissionRequest) {
	pending := permission.PendingPermission{ID: p.ID, SessionID: p.SessionID, ToolCallID: p.ToolCallID, ToolName: p.ToolName}
	i := slices.IndexFunc(w.pending, func(q permission.PendingPermission) bool { return q.ID == p.ID })
	if i < 0 {
		w.pending = append(w.pending, pending)
		return
	}
	w.pending[i] = pending
}

// applyMessage turns message events into the full-message updates the TUI
// expects, rebuilding streamed messages from appends. An append the store
// can't place refetches the message's session.
func (w *Workspace) applyMessage(ctx context.Context, ev api.Event) []tea.Msg {
	w.mu.Lock()
	refetch, err := w.transcript.Apply(ev)
	var id string
	if err == nil && refetch == "" {
		switch ev.Type {
		case api.EventMessageAppend:
			var a api.PartAppend
			_ = json.Unmarshal(ev.Data, &a)
			id = a.MessageID
		default:
			var m api.Message
			_ = json.Unmarshal(ev.Data, &m)
			id = m.ID
		}
	}
	msg, ok := w.transcript.Messages[id]
	w.mu.Unlock()
	if err != nil {
		slog.Warn("Failed to apply a message event", "error", err)
		return nil
	}
	if refetch != "" {
		return w.refetch(ctx, refetch)
	}
	if ev.Type == api.EventMessageDeleted {
		var m api.Message
		if json.Unmarshal(ev.Data, &m) != nil {
			return nil
		}
		gone, err := apiconv.FromMessage(m)
		if err != nil {
			return nil
		}
		return []tea.Msg{pubsub.Event[message.Message]{Type: pubsub.DeletedEvent, Payload: gone, MustDeliver: true}}
	}
	if !ok {
		return nil
	}
	return []tea.Msg{pubsub.Event[message.Message]{Type: eventType(ev.Type), Payload: msg.Clone(), MustDeliver: ev.Class == api.ClassOrdered}}
}

// refetch reloads the session holding message id, which the store missed
// the start of, and sends its current state.
func (w *Workspace) refetch(ctx context.Context, messageID string) []tea.Msg {
	sessionID := ""
	w.mu.Lock()
	if m, ok := w.transcript.Messages[messageID]; ok {
		sessionID = m.SessionID
	}
	w.mu.Unlock()
	if sessionID == "" {
		return nil
	}
	msgs, err := w.listMessages(ctx, sessionID)
	if err != nil {
		return nil
	}
	for _, m := range msgs {
		if m.ID == messageID {
			return []tea.Msg{pubsub.Event[message.Message]{Type: pubsub.UpdatedEvent, Payload: m}}
		}
	}
	return nil
}

func (w *Workspace) settleTurns(snap api.Snapshot, gone error) {
	running := map[string]bool{}
	resumedBy := map[string]string{}
	for _, s := range snap.Scopes {
		busy := s.BusyStates
		if s.BusyState != nil {
			busy = append(busy, *s.BusyState)
		}
		for _, b := range busy {
			running[b.TurnID] = true
			resumedBy[b.Resumes] = b.TurnID
		}
	}
	for _, turnID := range slices.Sorted(maps.Keys(w.turns)) {
		ch := w.turns[turnID]
		if running[turnID] {
			continue
		}
		delete(w.turns, turnID)
		if next, ok := resumedBy[turnID]; ok {
			w.turns[next] = ch
			continue
		}
		ch <- gone
	}
}

const maxFinished = 64

func (w *Workspace) finishTurn(turnID string, err error) {
	w.mu.Lock()
	ch, ok := w.turns[turnID]
	delete(w.turns, turnID)
	if !ok {
		if w.finished == nil {
			w.finished = map[string]error{}
		}
		w.finished[turnID] = err
		w.finishedOrder = append(w.finishedOrder, turnID)
		if len(w.finishedOrder) > maxFinished {
			delete(w.finished, w.finishedOrder[0])
			w.finishedOrder = w.finishedOrder[1:]
		}
	}
	w.mu.Unlock()
	if ok {
		ch <- err
	}
}

func (w *Workspace) waitTurn(turnID string) chan error {
	done := make(chan error, 1)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err, ok := w.finished[turnID]; ok {
		delete(w.finished, turnID)
		done <- err
		return done
	}
	w.turns[turnID] = done
	return done
}
