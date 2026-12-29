package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

var (
	// errAnvilExiting is the cause of a background call cancelled because
	// Anvil is quitting or reloading.
	errAnvilExiting = errors.New("anvil is exiting")
	// errBackgroundClosed refuses a new background call once Anvil has
	// started interrupting the running ones.
	errBackgroundClosed = errors.New("background task calls are closed")
)

// foregroundNote starts the result of a run_in_background call that ran
// in the foreground.
const foregroundNote = "run_in_background was ignored: this session can't be woken to receive a background result, so the task ran in the foreground."

// WithBackgroundTasks lets top-level sessions run task calls in the
// background while interactive reports true. instanceID names this
// process in each call's row, for restart recovery. Without it, every
// task call runs in the foreground.
func WithBackgroundTasks(instanceID string, interactive func() bool) CoordinatorOption {
	return func(c *coordinator) {
		c.instanceID = instanceID
		c.interactive = interactive
	}
}

// BackgroundTask is a background task call that is still running.
type BackgroundTask struct {
	CallID, ChildSessionID, ParentSessionID string
	Handle, Description, AgentType          string
	StartedAt                               time.Time
}

// backgroundCall is a registered background call and how to stop it.
type backgroundCall struct {
	BackgroundTask
	cancel context.CancelCauseFunc
	// done is closed once the call's end is recorded and its lease
	// released, or it failed to start.
	done     chan struct{}
	doneOnce sync.Once
}

func (b *backgroundCall) closeDone() {
	b.doneOnce.Do(func() { close(b.done) })
}

// backgroundCalls is the registry of running background calls. An entry
// is added before the task tool returns and removed by its goroutine
// last, so an empty registry means every call's row is durable.
type backgroundCalls struct {
	mu     sync.Mutex
	closed bool
	byCall map[string]*backgroundCall
	// unwritten holds the ends of calls whose rows still say running
	// because recording the end failed; adoption writes them.
	unwritten map[string]callEnd
}

func (b *backgroundCalls) add(call *backgroundCall) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errBackgroundClosed
	}
	if b.byCall == nil {
		b.byCall = make(map[string]*backgroundCall)
	}
	b.byCall[call.CallID] = call
	return nil
}

// setHandle names the call's subagent once its identity is stored.
func (b *backgroundCalls) setHandle(call *backgroundCall, handle string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	call.Handle = handle
}

func (b *backgroundCalls) remove(callID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.byCall, callID)
}

func (b *backgroundCalls) has(callID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byCall[callID] != nil
}

func (b *backgroundCalls) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.byCall)
}

// tasks returns the running calls of parentID ("" for all), oldest first.
func (b *backgroundCalls) tasks(parentID string) []BackgroundTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	var tasks []BackgroundTask
	for _, call := range b.byCall {
		if parentID == "" || call.ParentSessionID == parentID {
			tasks = append(tasks, call.BackgroundTask)
		}
	}
	slices.SortFunc(tasks, func(x, y BackgroundTask) int {
		return cmp.Or(x.StartedAt.Compare(y.StartedAt), cmp.Compare(x.CallID, y.CallID))
	})
	return tasks
}

// waitEnded waits up to d for the running calls among callIDs to release
// their leases, and returns the IDs of those that didn't.
func (b *backgroundCalls) waitEnded(ctx context.Context, d time.Duration, callIDs []string) []string {
	b.mu.Lock()
	var calls []*backgroundCall
	for _, id := range callIDs {
		if call := b.byCall[id]; call != nil {
			calls = append(calls, call)
		}
	}
	b.mu.Unlock()
	timer := time.NewTimer(d)
	defer timer.Stop()
	var held []string
	expired := false
	for _, call := range calls {
		select {
		case <-call.done:
			continue
		default:
		}
		if expired {
			held = append(held, call.CallID)
			continue
		}
		select {
		case <-call.done:
		case <-timer.C:
			expired = true
			held = append(held, call.CallID)
		case <-ctx.Done():
			expired = true
			held = append(held, call.CallID)
		}
	}
	return held
}

// close refuses new calls and returns the running ones.
func (b *backgroundCalls) close() []*backgroundCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	calls := make([]*backgroundCall, 0, len(b.byCall))
	for _, call := range b.byCall {
		calls = append(calls, call)
	}
	return calls
}

// reopen lets new calls start again.
func (b *backgroundCalls) reopen() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = false
}

// handlesByChild maps each running call's child session to its handle.
func (b *backgroundCalls) handlesByChild() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	handles := make(map[string]string, len(b.byCall))
	for _, call := range b.byCall {
		handles[call.ChildSessionID] = call.Handle
	}
	return handles
}

// RunningBackgroundTasks implements Coordinator.
func (c *coordinator) RunningBackgroundTasks(parentSessionID string) []BackgroundTask {
	return c.background.tasks(parentSessionID)
}

// BackgroundRequester implements Coordinator.
func (c *coordinator) BackgroundRequester(sessionID string) string {
	handles := c.background.handlesByChild()
	// Every session between a running background child and sessionID
	// runs a task call, so the leases hold the whole chain.
	for id := sessionID; id != ""; id = c.leases.parentOf(id) {
		if handle, ok := handles[id]; ok {
			return handle
		}
	}
	return ""
}

// backgroundAvailable reports whether sessionID can run a task call in
// the background: a top-level session in a process that can wake it. It
// fails when sessionID can't be loaded.
func (c *coordinator) backgroundAvailable(ctx context.Context, sessionID string) (bool, error) {
	if !c.canWake() {
		return false, nil
	}
	sess, err := c.sessions.Get(ctx, sessionID)
	if err != nil {
		return false, fmt.Errorf("load session %s: %w", sessionID, err)
	}
	return sess.Conversational(), nil
}

// canWake reports whether this process can wake sessions to deliver
// background results: the interactive TUI, with a notice queue.
func (c *coordinator) canWake() bool {
	return c.interactive != nil && c.interactive() && c.jobEvents != nil
}

// runSubAgentInBackground starts a task call that reports through a
// notice instead of its tool result. Before returning, it does everything
// that lets the call be found again: the lease, the child session, its
// identity and the running row, and the registry entry. The rest runs in
// a goroutine that owns the lease from then on.
func (c *coordinator) runSubAgentInBackground(ctx context.Context, params subAgentParams) (fantasy.ToolResponse, error) {
	tc, child, kind := c.newTaskCall(params)
	leadJobs(&child, params)
	entry := newBackgroundCall(tc, child, params)
	held, refusal, err := c.holdInBackground(ctx, tc, child, entry)
	if held == nil {
		return refusal, err
	}

	created := !child.Existing
	if created {
		_, err = c.sessions.CreateTaskSession(held.ctx, child.ID, child.ParentID, child.Title)
		if err != nil {
			held.release()
			return fantasy.ToolResponse{}, fmt.Errorf("create session: %w", err)
		}
		child.Existing = true
	}
	tc.background = true
	err = c.recordTaskCall(held.ctx, tc, child.ID, kind)
	if err != nil {
		if created {
			if delErr := c.sessions.Delete(held.ctx, child.ID); delErr != nil {
				slog.Warn("Failed to delete a subagent session that failed to start", "session", child.ID, "error", delErr)
			}
		}
		held.release()
		return fantasy.NewTextErrorResponse(fmt.Sprintf("Failed to start subagent: %s", err)), nil
	}
	c.background.setHandle(entry, tc.handle)
	held.finish(c, tc, child, entry)

	return withDelivery(fantasy.NewTextResponse(fmt.Sprintf(
		"Started subagent %s in the background. Its result will arrive as a notice on its own; don't poll, sleep or redo its work while waiting.\n\nsubagent_id: %s",
		tc.handle, tc.handle,
	)), TaskDeliveryBackground, child.ID), nil
}

func newBackgroundCall(tc *taskCall, child childSession, params subAgentParams) *backgroundCall {
	return &backgroundCall{
		BackgroundTask: BackgroundTask{
			CallID: tc.id, ChildSessionID: child.ID, ParentSessionID: params.SessionID,
			Handle: tc.handle, Description: params.SessionTitle, AgentType: params.AgentType, StartedAt: time.Now(),
		},
		done: make(chan struct{}),
	}
}

type heldCall struct {
	ctx     context.Context
	release func()
}

func (c *coordinator) holdInBackground(ctx context.Context, tc *taskCall, child childSession, entry *backgroundCall) (*heldCall, fantasy.ToolResponse, error) {
	callCtx, cancelCall := context.WithCancelCause(context.WithoutCancel(ctx))
	entry.cancel = cancelCall
	lease, refusal, err := c.acquireOrFollowUp(ctx, tc, child.ID, cancelCall)
	if lease == nil {
		cancelCall(nil)
		return nil, refusal, err
	}
	tc.lease = lease
	lease.closeLead, lease.lastQuestion = tc.params.closeLead, tc.params.lastQuestion
	if err := c.background.add(entry); err != nil {
		c.leases.release(lease)
		cancelCall(nil)
		return nil, fantasy.NewTextErrorResponse("Anvil is exiting, so no new background task can start."), nil
	}
	stopOnExit := context.AfterFunc(c.lifetime, func() { cancelCall(errAnvilExiting) })
	release := func() {
		c.leases.release(lease)
		c.callReleased(tc)
		stopOnExit()
		cancelCall(nil)
		c.background.remove(tc.id)
		// Closed here too, so an interrupt that listed a call which then
		// failed to start doesn't wait for it.
		entry.closeDone()
	}
	return &heldCall{ctx: callCtx, release: release}, fantasy.ToolResponse{}, nil
}

func (h *heldCall) finish(c *coordinator, tc *taskCall, child childSession, entry *backgroundCall) {
	go func() {
		// Release the lease, then deregister: an empty registry means
		// every call's end is recorded.
		defer h.release()
		c.finishInBackground(h.ctx, tc, child, entry)
	}()
}

func (c *coordinator) continueBackgroundCall(ctx context.Context, call session.SubagentCall, m restart.Marker) error {
	messageID, toolCallID, ok := c.sessions.ParseAgentToolSessionID(call.ID)
	if !ok {
		return fmt.Errorf("background task call %s has a malformed ID", call.ID)
	}
	pending, err := c.pendingBackgroundCall(ctx, call.ID)
	if err != nil {
		return err
	}
	sub, err := c.sessions.GetSubagentByHandle(ctx, pending.ParentSessionID, pending.Handle)
	if err != nil {
		return fmt.Errorf("load subagent %s: %w", pending.Handle, err)
	}
	override, unavailable := c.storedModelOverride(sub)
	if unavailable != "" {
		return errors.New(unavailable)
	}
	agent, err := c.getOrBuildAgent(ctx, sub.AgentType, sub.Depth, override)
	if err != nil {
		return fmt.Errorf("build agent %q: %w", sub.AgentType, err)
	}
	replies, err := c.repliesSince(ctx, sub.SessionID, call.CreatedAt)
	if err != nil {
		return err
	}
	params := subAgentParams{
		Agent: agent, AgentType: sub.AgentType, Depth: sub.Depth, SessionID: pending.ParentSessionID,
		AgentMessageID: messageID, ToolCallID: toolCallID, SessionTitle: pending.Description, Resume: &sub, Background: true,
		afterRestart:  &restartedCall{marker: &m},
		resumeOptions: resumeOptions{closeLead: m.CloseLead, lastQuestion: m.LastQuestion},
	}
	tc, child, _ := c.newTaskCall(params)
	leadJobs(&child, params)
	tc.background, tc.replies, tc.childID = true, replies, child.ID
	entry := newBackgroundCall(tc, child, params)
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, pending.ParentSessionID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, messageID)
	ctx = context.WithValue(ctx, tools.RootSessionIDContextKey, pending.ParentSessionID)
	held, refusal, err := c.holdInBackground(ctx, tc, child, entry)
	if err != nil {
		return err
	}
	if held == nil {
		return errors.New(refusal.Content)
	}
	held.finish(c, tc, child, entry)
	return nil
}

func (c *coordinator) pendingBackgroundCall(ctx context.Context, id string) (session.BackgroundCall, error) {
	calls, err := c.sessions.ListPendingBackgroundCalls(ctx)
	if err != nil {
		return session.BackgroundCall{}, fmt.Errorf("list background task calls: %w", err)
	}
	for _, call := range calls {
		if call.ID == id {
			return call, nil
		}
	}
	return session.BackgroundCall{}, fmt.Errorf("background task call %s isn't pending", id)
}

func (c *coordinator) repliesSince(ctx context.Context, sessionID string, since int64) ([]string, error) {
	msgs, err := c.messages.List(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list messages of %s: %w", sessionID, err)
	}
	var replies []string
	for _, m := range msgs {
		if m.Role != message.Assistant || m.CreatedAt < since || len(m.ToolCalls()) > 0 {
			continue
		}
		if text := m.Content().Text; text != "" {
			replies = append(replies, text)
		}
	}
	return replies, nil
}

// finishInBackground runs a background call to its end, records its state
// and notice, and queues the notice for the parent. The notice is reserved
// before the child's jobs are handed to the parent, so a handed job's
// notice can't arrive ahead of the result that introduces it.
func (c *coordinator) finishInBackground(ctx context.Context, tc *taskCall, child childSession, entry *backgroundCall) {
	handedOff, err := c.inChildSession(ctx, child, func(ctx context.Context, sessionID string) error {
		err := c.runTaskAttempts(ctx, tc, sessionID)
		c.jobEvents.ReserveChildResult(tc.id, tc.params.SessionID)
		return err
	})
	if errors.Is(err, ErrRestarting) {
		c.jobEvents.DropChildResult(tc.id)
		c.finaliseLease(ctx, tc, err)
		return
	}
	// When the child never ran, nothing was reserved yet; reserving again
	// is a no-op.
	c.jobEvents.ReserveChildResult(tc.id, tc.params.SessionID)
	c.finaliseLease(ctx, tc, err)
	// A background call always has a handle, so response turns every
	// error into a tool error and never returns one itself.
	resp, _ := tc.response(err, handedOff)
	state := backgroundState(err, resp)
	waiting := false
	if child.Jobs == keepJobs {
		var jobs string
		jobs, waiting = c.settleLeadJobs(ctx, child.ID, tc.params.SessionID, state)
		if jobs != "" {
			resp, _ = tc.response(err, jobs)
		}
	}
	tc.endState = state
	end := callEnd{
		state: state, notice: childNotice(tc.handle, entry.AgentType, entry.Description, state, resp.Content),
		parentID: tc.params.SessionID, childID: child.ID, handle: tc.handle,
		closeLead: tc.params.closeLead, lastQuestion: tc.params.lastQuestion,
		waiting: waiting, tookUserInput: tc.tookUserInput(),
	}
	won, notice, err := c.endBackgroundRow(ctx, tc.id, end)
	if err != nil {
		// Kept for adoption to write later, rather than holding the
		// parent's notices or losing the result.
		c.background.keepUnwritten(tc.id, end)
	}
	if !won {
		c.jobEvents.DropChildResult(tc.id)
		return
	}
	c.publishCall(tc.id, child.ID, tc.params.SessionID, state)
	wake, aside := c.endWake(ctx, end)
	c.jobEvents.CompleteChildResult(jobevents.ChildResult{
		CallID: tc.id, Source: child.ID, Text: notice, Wake: wake, Aside: aside, Unsteered: !end.tookUserInput,
	})
}

// stateWake says whether a result in state wakes an idle parent: one the
// parent asked for, not one a human cancelled or Anvil interrupted.
func stateWake(state session.SubagentCallState) jobevents.Wake {
	switch state {
	case session.SubagentCallCompleted:
		return jobevents.WakeFree
	case session.SubagentCallFailed:
		return jobevents.WakeCapped
	default:
		return jobevents.WakeNever
	}
}

// endRowAttempts is how many times a call tries to record its end, and
// defaultEndRowDelay the wait between tries.
const (
	endRowAttempts     = 3
	defaultEndRowDelay = time.Second
)

// endBackgroundRow records how the call callID ended, and reports whether
// this process still owned it and the notice it stored. A failed write is
// retried a few times; the error it returns when none lands leaves the row
// running.
func (c *coordinator) endBackgroundRow(ctx context.Context, callID string, end callEnd) (bool, string, error) {
	ctx = context.WithoutCancel(ctx)
	var err error
	for attempt := range endRowAttempts {
		if attempt > 0 {
			// Short: the parent's notices are held until this lands.
			time.Sleep(cmp.Or(c.endRowDelay, defaultEndRowDelay))
		}
		writeCtx, cancel := context.WithTimeout(ctx, subagentCostTimeout)
		var won bool
		var stored string
		won, stored, err = c.endCallRow(writeCtx, callID, end)
		cancel()
		if err != nil {
			slog.Warn("Failed to record the end of a background task call", "call", callID, "attempt", attempt+1, "error", err)
			continue
		}
		if !won {
			slog.Warn("Background task call was adopted by another Anvil process; dropping its notice", "call", callID)
		}
		return won, stored, nil
	}
	return false, end.notice, err
}

// callEnd is how a background call ended, which its row records, kept
// when the row couldn't record it.
type callEnd struct {
	state             session.SubagentCallState
	notice            string
	parentID, childID string
	// handle names the call's subagent; closeLead marks a lead_close
	// call, whose end also closes the lead, with lastQuestion as in
	// resumeOptions.
	handle       string
	closeLead    bool
	lastQuestion int64
	waiting      bool
	// tookUserInput is the call's taskCall.tookUserInput.
	tookUserInput bool
}

func (b *backgroundCalls) keepUnwritten(callID string, end callEnd) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.unwritten == nil {
		b.unwritten = make(map[string]callEnd)
	}
	b.unwritten[callID] = end
}

func (b *backgroundCalls) takeUnwritten(callID string) (callEnd, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	end, ok := b.unwritten[callID]
	delete(b.unwritten, callID)
	return end, ok
}

// backgroundState is the state a background call that ended with err and
// resp is recorded in. Only the call's own error says it was cancelled, so
// a quit that lands during the wrap-up of a call that already finished or
// failed doesn't change how it ended.
func backgroundState(err error, resp fantasy.ToolResponse) session.SubagentCallState {
	switch {
	case errors.Is(err, ErrRestarting):
		return session.SubagentCallRunning
	case errors.Is(err, errAnvilExiting):
		return session.SubagentCallInterrupted
	case errors.Is(err, errCancelledByHuman):
		return session.SubagentCallCancelled
	case resp.IsError:
		return session.SubagentCallFailed
	}
	return session.SubagentCallCompleted
}

// childNotice renders a background call's notice for its parent: a header
// naming the subagent and how it ended, then its result indented under it.
func childNotice(handle, agentType, description string, state session.SubagentCallState, body string) string {
	var b strings.Builder
	b.WriteString(jobevents.SubagentResultHeader(handle, agentType, description, string(state)))
	for line := range strings.SplitSeq(strings.TrimRight(body, "\n"), "\n") {
		b.WriteString("\n")
		if line != "" {
			b.WriteString("  " + line)
		}
	}
	return b.String()
}

// interruptedText tells the parent how to resume a background call that
// Anvil interrupted.
func interruptedText(handle string) string {
	return fmt.Sprintf("Subagent `%s` was interrupted by an Anvil quit, reload or crash. Resume it with `task` and `resume=%s`.\n\nsubagent_id: %s", handle, handle, handle)
}

// interruptedNotice is the notice of a background call Anvil interrupted
// before it could record its end.
func interruptedNotice(handle, agentType, description string) string {
	return childNotice(handle, agentType, description, session.SubagentCallInterrupted, interruptedText(handle))
}

// AdoptBackgroundCalls implements Coordinator.
func (c *coordinator) AdoptBackgroundCalls(ctx context.Context) {
	// A process that can't wake sessions, such as `anvil run`, leaves
	// recovery to one that can.
	if !c.canWake() {
		return
	}
	c.recoverQuestions(ctx)
	calls, err := c.sessions.ListPendingBackgroundCalls(ctx)
	if err != nil {
		slog.Warn("Failed to list background task calls to adopt", "error", err)
		return
	}
	for _, call := range calls {
		if !c.adopts(ctx, call.ParentSessionID) {
			continue
		}
		// A live call owns a running row: one in a live process, but in
		// this process only while registered. An unregistered row of this
		// process is an orphan, such as after a failed end-of-call write.
		// A finished row's notice is queued whoever holds it, since the
		// delivery claim decides which process sends it.
		owned := call.State == session.SubagentCallRunning && !jobstore.InstanceDead(call.InstanceID, call.Pid, call.InstanceStartToken, jobstore.HeartbeatUnknown, c.instanceID) &&
			(call.InstanceID != c.instanceID || c.background.has(call.ID))
		if owned || c.jobEvents.HasChildResult(call.ID) {
			continue
		}
		if call.State == session.SubagentCallRunning && c.awaitsResume(ctx, call.ID) {
			continue
		}
		if call.State != session.SubagentCallRunning {
			stored, err := c.sessions.GetSubagentCall(ctx, call.ID)
			if err != nil {
				slog.Warn("Failed to load a background task call's notice", "call", call.ID, "error", err)
				continue
			}
			// A recovered result may be old, so it waits for the user
			// instead of waking the parent.
			c.jobEvents.AddChildResult(jobevents.ChildResult{CallID: call.ID, SessionID: call.ParentSessionID, Text: stored.Result})
			continue
		}
		if end, ok := c.background.takeUnwritten(call.ID); ok {
			c.writeUnwritten(ctx, call.ID, end)
			continue
		}
		notice := interruptedNotice(call.Handle, call.AgentType, call.Description)
		won, err := c.sessions.EndBackgroundSubagentCall(ctx, call.ID, call.InstanceID, session.SubagentCallInterrupted, notice)
		if err != nil {
			slog.Warn("Failed to mark an orphaned background task call interrupted", "call", call.ID, "error", err)
			continue
		}
		if !won {
			// Its process ended it after all, or another process adopted
			// it; the next pass sees how it ended.
			continue
		}
		c.publishCall(call.ID, call.SessionID, call.ParentSessionID, session.SubagentCallInterrupted)
		c.rollUpChildCost(ctx, call.SessionID, call.ID)
		c.jobEvents.AddChildResult(jobevents.ChildResult{CallID: call.ID, SessionID: call.ParentSessionID, Text: notice})
	}
}

func (c *coordinator) awaitsResume(ctx context.Context, callID string) bool {
	if c.restarts == nil {
		return false
	}
	has, err := c.restarts.store.HasCallMarker(ctx, callID)
	if err != nil {
		slog.Warn("Failed to look up a background task call's resume marker", "call", callID, "error", err)
		return true
	}
	return has
}

// adopts reports whether this process queues or adopts the calls of
// parentID. Only the chief's process does for the chief, and the chief's
// process does for no other top-level session, which it never runs.
func (c *coordinator) adopts(ctx context.Context, parentID string) bool {
	if !c.chiefMode() {
		return session.RefuseChiefWrite(ctx, c.sessions, false, parentID) == nil
	}
	if parentID == c.chiefID() {
		return true
	}
	parent, err := c.sessions.Get(ctx, parentID)
	if err != nil {
		slog.Warn("Failed to load a background task call's parent", "session", parentID, "error", err)
		return false
	}
	return !parent.Conversational()
}

// writeUnwritten records the end of this process's call that it failed to
// record when the call ended, and queues its real notice. A failure keeps
// it for the next pass.
func (c *coordinator) writeUnwritten(ctx context.Context, callID string, end callEnd) {
	won, notice, err := c.endCallRow(ctx, callID, end)
	if err != nil {
		slog.Warn("Failed again to record the end of a background task call", "call", callID, "error", err)
		c.background.keepUnwritten(callID, end)
		return
	}
	if won {
		c.publishCall(callID, end.childID, end.parentID, end.state)
		wake, aside := c.endWake(ctx, end)
		c.jobEvents.AddChildResult(jobevents.ChildResult{
			CallID: callID, SessionID: end.parentID, Source: end.childID, Text: notice, Wake: wake, Aside: aside, Unsteered: !end.tookUserInput,
		})
	}
}

// InterruptBackgroundTasks implements Coordinator.
func (c *coordinator) InterruptBackgroundTasks(ctx context.Context) (reopen func()) {
	calls := c.background.close()
	for _, call := range calls {
		call.cancel(errAnvilExiting)
	}
	for _, call := range calls {
		select {
		case <-call.done:
		case <-ctx.Done():
			// Left running for restart recovery.
			slog.Warn("Background task call didn't record its end before Anvil exited", "call", call.CallID)
		}
	}
	return c.background.reopen
}
