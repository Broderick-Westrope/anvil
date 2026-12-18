package agent

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"charm.land/fantasy"
	"github.com/google/uuid"

	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// errRestartCancelled is the cause of a run the drain deadline cancelled,
// so it isn't taken for the user's cancel.
var errRestartCancelled = errors.New("cancelled for an Anvil restart")

const (
	// restartInterruptedToolResult answers the tool calls of a step the
	// drain deadline cancelled.
	restartInterruptedToolResult = "Interrupted by an Anvil restart"
	// restartCancelledTitle is shown on a step the drain deadline
	// cancelled.
	restartCancelledTitle = "Stopped for an Anvil restart"
	// DefaultDrainDeadline is how long a drain lets turns finish their
	// step before cancelling them.
	DefaultDrainDeadline = 2 * time.Minute
	// compactionCap is how long a drain lets a running compaction go on,
	// past the deadline, unless DrainOptions.NoCompactionExtension.
	compactionCap = 5 * time.Minute
	// drainUnwindWait bounds the wait for cancelled turns to unwind.
	drainUnwindWait = 5 * time.Second
	// maxResumeAttempts is how many times a marker's resume is tried
	// before it's dropped, so a resume that crashes Anvil can't loop.
	maxResumeAttempts = 3
	// restartContinueText is the harness's message to a resumed turn.
	restartContinueText = "Anvil restarted for an update; continue where you left off."
	// restartedCallText is the result of a foreground task call whose
	// child a restart stopped.
	restartedCallText = "The subagent was stopped by an Anvil restart before it finished. Resume it with `task` and this subagent_id once Anvil is back."
)

// DrainOptions tunes a drain.
type DrainOptions struct {
	// NoCompactionExtension cancels a running compaction at the deadline
	// like any turn, for a stop that can't wait, such as on SIGTERM.
	NoCompactionExtension bool
	// GrantsFirst writes session grants before waiting for turns rather
	// than after, for a stop that may be killed before it ends, such as on
	// SIGTERM. Grants made while it waits are lost.
	GrantsFirst bool
	// AtStart, when set, runs once the drain stops admitting work and
	// before it waits for turns, such as to kill shell jobs, whose
	// notices then wait for the restart.
	AtStart func()
}

// restarts is where the process keeps what a restart carries, and the
// process it keeps it as.
type restarts struct {
	store *restart.Store
	self  jobstore.Runner
}

// WithRestarts keeps the resume markers and carried prompts, steers and
// grants of a restart in store, as the process self. Without it, a drain
// still stops turns but keeps nothing for ResumeAfterRestart.
func WithRestarts(store *restart.Store, self jobstore.Runner) CoordinatorOption {
	return func(c *coordinator) { c.restarts = &restarts{store: store, self: self} }
}

// restartCancelled reports whether the drain deadline cancelled ctx.
func restartCancelled(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errRestartCancelled)
}

// stopForRestart writes the resume marker of t, which a restart stopped
// after a step or cancelled at the drain deadline, and returns
// ErrRestarting. A turn cancelled while compacting had finished its last
// step and resumes by compacting. Only top-level turns and task calls'
// child turns get a marker; other subagent runs are rerun by their
// callers.
func (a *sessionAgent) stopForRestart(ctx context.Context, t *turn) error {
	if a.restarts == nil {
		return ErrRestarting
	}
	var callID string
	if t.call.steering != nil {
		callID = t.call.steering.callID
	}
	if t.parentSessionID != "" && callID == "" {
		return ErrRestarting
	}
	m := restart.Marker{
		Owner:            a.restarts.self,
		SessionID:        t.call.SessionID,
		LeafMessageID:    t.currentLeaf(),
		CallID:           callID,
		LastStepFinished: t.stoppedForRestart || t.shouldSummarize,
		DueToCompact:     t.dueToCompact || t.shouldSummarize,
		AgentType:        a.agentName,
		Provider:         t.largeModel.ModelCfg.Provider,
		Model:            t.largeModel.ModelCfg.Model,
		Wake:             t.call.wake,
		HarnessPrompt:    t.call.harnessPrompt,
		DeferredCalls:    t.deferredCalls(),
	}
	if t.assistant != nil {
		m.AssistantMessageID = t.assistant.ID
	}
	if owner, ok := ctx.Value(ownerKey{}).(*submissionOwner); ok && owner != nil {
		m.TurnID = owner.turnID
		m.UserTurn = owner.userTurn
		m.Unwatched = owner.unwatched
		m.ContinuesUserTurn = owner.continuesUserTurn
	}
	if err := a.restarts.store.SaveMarker(context.WithoutCancel(ctx), m); err != nil {
		slog.Error("Failed to save a stopped turn's resume marker", "session", m.SessionID, "error", err)
	}
	if len(m.DeferredCalls) == 0 {
		return ErrRestarting
	}
	stop := &deferringStop{}
	for _, call := range m.DeferredCalls {
		stop.toolCallIDs = append(stop.toolCallIDs, call.ToolCallID)
	}
	return stop
}

// deferringStop is ErrRestarting for a turn whose last step deferred the
// tool calls toolCallIDs.
type deferringStop struct {
	toolCallIDs []string
}

func (s *deferringStop) Error() string { return ErrRestarting.Error() }

func (s *deferringStop) Unwrap() error { return ErrRestarting }

// deferredToolCallIDs returns the tool calls the turn that ended with err
// deferred for a restart.
func deferredToolCallIDs(err error) []string {
	var stop *deferringStop
	if errors.As(err, &stop) {
		return stop.toolCallIDs
	}
	return nil
}

// Drain implements Coordinator. Waiting permission prompts are withdrawn
// at once, deferring their calls to the resume. Prompts are carried at the start, in case
// the process is killed before the end, and again at the end for those
// sent meanwhile; each carry takes them out of their queues.
func (c *coordinator) Drain(ctx context.Context, deadline time.Duration, opts DrainOptions) error {
	run, first := c.drains.join(deadline, opts)
	if !first {
		var grantsErr error
		if opts.GrantsFirst && run.takeGrants() {
			grantsErr = c.carryGrants(ctx)
		}
		return errors.Join(grantsErr, c.drains.wait())
	}
	err := c.drain(ctx, run, opts)
	c.drains.finish(err)
	return err
}

// drainOnce runs one drain at a time and remembers it until reset. A
// drain asked for while one runs tightens it rather than running again.
type drainOnce struct {
	mu   sync.Mutex
	run  *drainRun
	done chan struct{}
	err  error
}

// join returns the drain running or run since the last reset, tightened
// to deadline and opts, or starts a new one, reporting true, for the
// caller to run and finish.
func (d *drainOnce) join(deadline time.Duration, opts DrainOptions) (*drainRun, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.run != nil {
		d.run.tighten(deadline, opts)
		return d.run, false
	}
	d.run = newDrainRun(deadline, opts)
	d.done = make(chan struct{})
	return d.run, true
}

// wait waits for the drain join found and returns its error.
func (d *drainOnce) wait() error {
	d.mu.Lock()
	done := d.done
	d.mu.Unlock()
	<-done
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

// finish records the running drain's end.
func (d *drainOnce) finish(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err = err
	close(d.done)
}

// reset lets the next drain run.
func (d *drainOnce) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.run = nil
	d.done = nil
	d.err = nil
}

// drainRun is a drain's deadline and options, which a later Drain may
// tighten while it waits for turns.
type drainRun struct {
	mu            sync.Mutex
	started       time.Time
	deadline      time.Time
	noExtension   bool
	grantsCarried bool
	// changed is closed, and replaced, when tighten changes anything.
	changed chan struct{}
}

func newDrainRun(deadline time.Duration, opts DrainOptions) *drainRun {
	now := time.Now()
	return &drainRun{
		started: now, deadline: now.Add(deadline), noExtension: opts.NoCompactionExtension,
		grantsCarried: opts.GrantsFirst, changed: make(chan struct{}),
	}
}

// tighten pulls the deadline in to deadline from now when that's sooner,
// and drops the compaction extension when opts does.
func (r *drainRun) tighten(deadline time.Duration, opts DrainOptions) {
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	if at := time.Now().Add(deadline); at.Before(r.deadline) {
		r.deadline, changed = at, true
	}
	if opts.NoCompactionExtension && !r.noExtension {
		r.noExtension, changed = true, true
	}
	if changed {
		close(r.changed)
		r.changed = make(chan struct{})
	}
}

// takeGrants reports whether the caller is the one to carry the grants,
// marking them carried.
func (r *drainRun) takeGrants() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.grantsCarried {
		return false
	}
	r.grantsCarried = true
	return true
}

// state returns the deadline, whether a compaction gets its extension,
// and the channel closed on the next change.
func (r *drainRun) state() (deadline time.Time, extend bool, changed <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deadline, !r.noExtension, r.changed
}

func (c *coordinator) drain(ctx context.Context, run *drainRun, opts DrainOptions) error {
	c.admission.startDrain()
	if deferrer, ok := c.permissions.(permission.Deferrer); ok {
		deferrer.DeferPrompts()
	}
	if opts.AtStart != nil {
		opts.AtStart()
	}
	carryErr := c.carryPrompts(ctx)
	if opts.GrantsFirst {
		carryErr = errors.Join(carryErr, c.carryGrants(ctx))
	}
	c.waitForTurns(ctx, run)
	if run.takeGrants() {
		carryErr = errors.Join(carryErr, c.carryGrants(ctx))
	}
	return errors.Join(carryErr, c.carryPrompts(ctx), c.carrySteers(ctx))
}

// waitForTurns waits for running turns to stop after their step, and
// cancels those still running at run's deadline; a compaction gets until
// compactionCap from the drain's start unless run drops the extension.
// Each tightening of run takes effect at once.
func (c *coordinator) waitForTurns(ctx context.Context, run *drainRun) {
	if c.waitIdleUntil(ctx, run, func() (time.Time, bool) {
		deadline, _, _ := run.state()
		return deadline, false
	}) {
		return
	}
	c.admission.cancelRuns(errRestartCancelled, func(o *submissionOwner) bool {
		_, extend, _ := run.state()
		return !extend || !o.compacting.Load()
	})
	if !c.waitIdleUntil(ctx, run, func() (time.Time, bool) {
		_, extend, _ := run.state()
		return run.started.Add(compactionCap), !extend
	}) {
		c.admission.cancelRuns(errRestartCancelled, func(*submissionOwner) bool { return true })
	}
	c.admission.waitIdle(ctx, drainUnwindWait)
}

// waitIdleUntil waits for no run to be in flight until the time until
// returns, looking again whenever run changes, and reports whether none
// is. until's second result ends the wait early, as unmet.
func (c *coordinator) waitIdleUntil(ctx context.Context, run *drainRun, until func() (time.Time, bool)) bool {
	for {
		at, giveUp := until()
		if giveUp {
			return false
		}
		_, _, changed := run.state()
		waitCtx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-changed:
				cancel()
			case <-waitCtx.Done():
			}
		}()
		idle := c.admission.waitIdle(waitCtx, time.Until(at))
		tightened := waitCtx.Err() != nil && ctx.Err() == nil
		cancel()
		if idle {
			return true
		}
		if !tightened {
			return false
		}
	}
}

// carryPrompts writes every session's queued prompts for the restart and
// takes them out of their queues. Prompts that fail to write stay queued.
func (c *coordinator) carryPrompts(ctx context.Context) error {
	if c.restarts == nil {
		return nil
	}
	queued := c.admission.queuedPrompts()
	if len(queued) == 0 {
		return nil
	}
	prompts := make([]restart.Prompt, 0, len(queued))
	for _, q := range queued {
		prompts = append(prompts, restart.Prompt{
			SessionID: q.sessionID, Prompt: q.prompt, Text: q.input.Text,
			Attachments: q.input.Attachments, Skills: q.input.Skills,
		})
	}
	if err := c.restarts.store.CarryPrompts(context.WithoutCancel(ctx), c.restarts.self, prompts); err != nil {
		return err
	}
	c.admission.dropCarried(queued)
	return nil
}

// carrySteers writes the steers handed back to the human for the restart
// and forgets them here.
func (c *coordinator) carrySteers(ctx context.Context) error {
	if c.restarts == nil {
		return nil
	}
	c.returnedMu.Lock()
	returned := slices.Clone(c.returned)
	c.returnedMu.Unlock()
	if len(returned) == 0 {
		return nil
	}
	steers := make([]restart.Steers, 0, len(returned))
	for _, r := range returned {
		steers = append(steers, restart.Steers{RootSessionID: r.RootSessionID, SessionID: r.SessionID, Steers: r.Steers, Reason: r.Reason, Client: r.Client})
	}
	if err := c.restarts.store.CarrySteers(context.WithoutCancel(ctx), c.restarts.self, steers); err != nil {
		return err
	}
	c.returnedMu.Lock()
	c.returned = slices.DeleteFunc(c.returned, func(r SubagentSteersReturned) bool {
		return slices.ContainsFunc(returned, func(carried SubagentSteersReturned) bool { return carried.ID == r.ID })
	})
	c.returnedMu.Unlock()
	return nil
}

// grantCarrier is a permission service whose session grants a restart
// can carry.
type grantCarrier interface {
	ExportSessionGrants() []permission.SessionGrants
	ImportSessionGrants(grants []permission.SessionGrants)
}

// carryGrants writes every session's permission grants for the restart.
func (c *coordinator) carryGrants(ctx context.Context) error {
	carrier, ok := c.permissions.(grantCarrier)
	if c.restarts == nil || !ok {
		return nil
	}
	var grants []restart.Grants
	for _, g := range carrier.ExportSessionGrants() {
		grants = append(grants, restart.Grants(g))
	}
	return c.restarts.store.CarryGrants(context.WithoutCancel(ctx), c.restarts.self, grants)
}

// ResumeAfterRestart implements Coordinator. Grants come first, so no
// resumed turn asks again, and each marker's resume is admitted before
// its session's prompts, which queue behind it.
func (c *coordinator) ResumeAfterRestart(ctx context.Context) error {
	c.drains.reset()
	keepErr := c.admission.keepAllClaims(ctx)
	// Released once the resume pass has admitted or queued its work, so a
	// session waiting for it is never left unclaimed.
	defer c.admission.releaseKept()
	c.admission.endDrain()
	if deferrer, ok := c.permissions.(permission.Deferrer); ok {
		deferrer.ResumePrompts()
	}
	if c.restarts == nil {
		return keepErr
	}
	return errors.Join(keepErr, c.restoreGrants(ctx), c.restoreSteers(ctx), c.resumeMarkers(ctx), c.restorePrompts(ctx))
}

func (c *coordinator) restoreGrants(ctx context.Context) error {
	grants, err := c.restarts.store.TakeGrants(ctx, c.restarts.self.InstanceID)
	if err != nil {
		return err
	}
	carrier, ok := c.permissions.(grantCarrier)
	if !ok || len(grants) == 0 {
		return nil
	}
	imported := make([]permission.SessionGrants, 0, len(grants))
	for _, g := range grants {
		imported = append(imported, permission.SessionGrants(g))
	}
	carrier.ImportSessionGrants(imported)
	return nil
}

func (c *coordinator) restoreSteers(ctx context.Context) error {
	steers, err := c.restarts.store.TakeSteers(ctx, c.restarts.self.InstanceID)
	if err != nil {
		return err
	}
	for _, st := range steers {
		c.returnSteers(SubagentSteersReturned{
			ID: uuid.NewString(), RootSessionID: st.RootSessionID, SessionID: st.SessionID,
			Steers: st.Steers, Reason: st.Reason, Client: st.Client,
		})
	}
	return nil
}

// restorePrompts queues each carried prompt again, in the order carried.
// A prompt that can't be queued stays carried.
func (c *coordinator) restorePrompts(ctx context.Context) error {
	return c.restorePromptsOf(ctx, c.restarts.self.InstanceID, func(string) bool { return true })
}

// restorePromptsOf queues again the prompts instanceID carried for the
// sessions here accepts.
func (c *coordinator) restorePromptsOf(ctx context.Context, instanceID string, here func(sessionID string) bool) error {
	prompts, err := c.restarts.store.Prompts(ctx, instanceID)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range prompts {
		if !here(p.SessionID) {
			continue
		}
		input := QueuedInput{Text: p.Text, Attachments: p.Attachments, Skills: p.Skills}
		// Under the coordinator's lifetime: a prompt that starts runs on
		// past this call.
		if _, err := c.SubmitInput(c.lifetime, p.SessionID, p.Prompt, input); err != nil {
			errs = append(errs, fmt.Errorf("restore a prompt carried for session %s: %w", p.SessionID, err))
			continue
		}
		errs = append(errs, c.restarts.store.DeleteCarried(ctx, p.ID))
	}
	return errors.Join(errs...)
}

// resumeMarkers resumes each of this instance's markers that a process
// resumes on its own: top-level turns. A foreground task call's child is
// left to its parent's resume.
func (c *coordinator) resumeMarkers(ctx context.Context) error {
	markers, err := c.restarts.store.Markers(ctx, c.restarts.self.InstanceID)
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range markers {
		errs = append(errs, c.resumeMarker(ctx, m))
	}
	return errors.Join(errs...)
}

func (c *coordinator) resumeMarker(ctx context.Context, m restart.Marker) error {
	if m.CallID != "" {
		return c.settleCallMarker(ctx, m)
	}
	attempts, err := c.restarts.store.Attempt(ctx, m.ID)
	if err != nil {
		return err
	}
	if attempts > maxResumeAttempts {
		c.publishRunFailed(ctx, m.SessionID, fmt.Errorf("anvil couldn't resume the turn a restart stopped after %d attempts; send a message to carry on", maxResumeAttempts))
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	sess, err := c.sessions.Get(ctx, m.SessionID)
	if err != nil || sess.ParentSessionID != "" {
		// The session is gone, or isn't one a process resumes on its own.
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	if sess.LeafMessageID != m.LeafMessageID {
		c.publishRunFailed(ctx, m.SessionID, errors.New("the conversation moved on while Anvil restarted, so the turn it stopped won't resume; send a message to carry on"))
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	if _, err := c.admission.submitDetached(c.lifetime, m.SessionID, c.resumeSubmission(m)); err != nil {
		return fmt.Errorf("resume turn %s of session %s: %w", m.TurnID, m.SessionID, err)
	}
	return c.restarts.store.DeleteMarker(ctx, m.ID)
}

// settleCallMarker handles a task call's marker. A foreground call's is
// left for its parent's resume. A background call's is dropped when the
// call no longer runs, such as when an old binary marked it interrupted;
// a running one continues on its row. One that can't continue is dropped
// too, so adoption interrupts the call and tells its parent how to
// resume it.
func (c *coordinator) settleCallMarker(ctx context.Context, m restart.Marker) error {
	call, err := c.sessions.GetSubagentCall(ctx, m.CallID)
	if err == nil && !call.Background {
		return nil
	}
	if err == nil && call.State == session.SubagentCallRunning && call.InstanceID == c.instanceID {
		if err := c.continueBackgroundCall(ctx, call); err != nil {
			slog.Warn("Failed to continue a background task call a restart stopped; it ends interrupted", "call", call.ID, "error", err)
		}
	}
	return c.restarts.store.DeleteMarker(ctx, m.ID)
}

// resumeSubmission is the work that resumes m's turn: compacting first if
// the turn was due to, then a turn that continues from a harness message.
func (c *coordinator) resumeSubmission(m restart.Marker) submission {
	return submission{
		prompt:            restartContinueText,
		continuation:      true,
		continuesUserTurn: m.UserTurn,
		resumes:           m.TurnID,
		run: func(ctx context.Context) (*fantasy.AgentResult, error) {
			result, err := c.resumeOwned(ctx, m)
			c.reportFailure(ctx, m.SessionID, err)
			return result, err
		},
	}
}

// resumeOwned resumes m's turn as its session's owner. A turn due to
// compact first answers its deferred calls against the leaf m holds, since
// compacting moves the leaf, then compacts, then goes on unless the leaf
// moved or the answers ended the turn.
func (c *coordinator) resumeOwned(ctx context.Context, m restart.Marker) (*fantasy.AgentResult, error) {
	goOn := true
	if m.DueToCompact && len(m.DeferredCalls) > 0 {
		held, answeredGoOn, err := c.answerDeferred(ctx, m)
		if err != nil || !held {
			return nil, err
		}
		m.DeferredCalls = nil
		goOn = answeredGoOn
	}
	if m.DueToCompact {
		if err := c.summarizeOwned(ctx, m.SessionID); err != nil {
			return nil, err
		}
	}
	if !goOn {
		return nil, nil
	}
	return c.runOwned(ctx, SessionAgentCall{
		SessionID: m.SessionID,
		Injections: []message.InjectionContent{{
			Source: message.InjectionSourceHarness, Kind: message.InjectionKindRestart, Text: restartContinueText,
		}},
		state:     &runState{},
		restarted: &m,
	})
}

// answerDeferred runs the calls m deferred on the orchestrator and writes
// their results, as a resumed turn does at its start. It reports whether
// the leaf m holds was still the session's, and whether the turn goes on.
func (c *coordinator) answerDeferred(ctx context.Context, m restart.Marker) (held, goOn bool, err error) {
	orch, ok := c.getOrchestrator().(*sessionAgent)
	if !ok {
		return false, false, errors.New("orchestrator is not a *sessionAgent")
	}
	sess, err := orch.sessions.Get(ctx, m.SessionID)
	if err != nil {
		return false, false, fmt.Errorf("get session %s: %w", m.SessionID, err)
	}
	t := &turn{a: orch, call: SessionAgentCall{SessionID: m.SessionID}, largeModel: orch.largeModel.Get(), session: sess, leaf: sess.LeafMessageID}
	written, goOn, err := t.runDeferred(ctx, m)
	return len(written) > 0, goOn, err
}

// AbandonRestart implements Coordinator.
func (c *coordinator) AbandonRestart(ctx context.Context, why string) error {
	if c.restarts == nil {
		return nil
	}
	self := c.restarts.self.InstanceID
	markers, err := c.restarts.store.Markers(ctx, self)
	if err != nil {
		return err
	}
	prompts, err := c.restarts.store.Prompts(ctx, self)
	if err != nil {
		return err
	}
	var errs []error
	var dropped []string
	for _, m := range markers {
		dropped = append(dropped, m.SessionID)
		errs = append(errs, c.restarts.store.DeleteMarker(ctx, m.ID))
	}
	for _, p := range prompts {
		dropped = append(dropped, p.SessionID)
		errs = append(errs, c.restarts.store.DeleteCarried(ctx, p.ID))
	}
	_, err = c.restarts.store.TakeSteers(ctx, self)
	errs = append(errs, err)
	_, err = c.restarts.store.TakeGrants(ctx, self)
	errs = append(errs, err)
	slices.Sort(dropped)
	for _, sessionID := range slices.Compact(dropped) {
		c.publishRunFailed(ctx, sessionID, fmt.Errorf("%s, so the turn or prompt Anvil stopped won't resume", why))
	}
	c.admission.releaseKept()
	return errors.Join(errs...)
}

// continueStoppedCall continues the task call a resume runs when a
// restart stopped its foreground child: in its existing call row, after
// the calls the child's own marker deferred, so the child's real result
// becomes the call's. It reports false for a call that never started, such
// as one made during the drain, which starts as usual.
func (c *coordinator) continueStoppedCall(ctx context.Context, callerDepth int, call fantasy.ToolCall) (bool, fantasy.ToolResponse, error) {
	sessionID, agentMessageID, err := subAgentOrigin(ctx)
	if err != nil {
		return true, fantasy.ToolResponse{}, err
	}
	callID := c.sessions.CreateAgentToolSessionID(agentMessageID, call.ID)
	row, err := c.sessions.GetSubagentCall(ctx, callID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fantasy.ToolResponse{}, nil
	}
	if err != nil {
		return true, fantasy.ToolResponse{}, fmt.Errorf("look up task call %s: %w", callID, err)
	}
	sub, err := c.sessions.GetSubagent(ctx, row.SessionID)
	if err != nil {
		return true, fantasy.ToolResponse{}, fmt.Errorf("look up subagent of task call %s: %w", callID, err)
	}
	override, refusal := c.storedModelOverride(sub)
	if refusal != "" {
		return true, fantasy.NewTextErrorResponse(refusal), nil
	}
	agent, err := c.getOrBuildAgent(ctx, sub.AgentType, callerDepth-1, override)
	if err != nil {
		return true, fantasy.ToolResponse{}, fmt.Errorf("building agent %q: %w", sub.AgentType, err)
	}
	restarted := &restartedCall{}
	if c.restarts != nil {
		m, ok, err := c.restarts.store.CallMarker(ctx, callID)
		if err != nil {
			return true, fantasy.ToolResponse{}, err
		}
		if ok {
			restarted.marker = &m
			if err := c.restarts.store.DeleteMarker(ctx, m.ID); err != nil {
				return true, fantasy.ToolResponse{}, err
			}
		}
	}
	slog.Info("Continuing a task call a restart stopped", "subagent_id", sub.Handle, "agent", sub.AgentType)
	resp, err := c.runSubAgent(ctx, subAgentParams{
		Agent:          agent,
		AgentType:      sub.AgentType,
		Depth:          sub.Depth,
		SessionID:      sessionID,
		AgentMessageID: agentMessageID,
		ToolCallID:     call.ID,
		Resume:         &sub,
		afterRestart:   restarted,
	})
	return true, resp, err
}

// newEpoch returns a short random name for this process's turn IDs.
func newEpoch() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ResumeStranded implements Coordinator. Each dead instance's markers and
// prompts are taken in turn, under the same rules as this instance's own.
func (c *coordinator) ResumeStranded(ctx context.Context, dir string) error {
	if c.restarts == nil {
		return nil
	}
	owners, err := c.restarts.store.Owners(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, o := range owners {
		if o.InstanceID == c.restarts.self.InstanceID || !jobstore.InstanceDead(o.InstanceID, o.PID, o.StartToken, jobstore.HeartbeatUnknown, c.restarts.self.InstanceID) {
			continue
		}
		here := func(sessionID string) bool { return c.strandedHere(ctx, dir, sessionID) }
		errs = append(errs, c.resumeStrandedMarkers(ctx, o.InstanceID, here), c.restorePromptsOf(ctx, o.InstanceID, here))
	}
	return errors.Join(errs...)
}

// resumeStrandedMarkers resumes the markers of the dead instance
// instanceID whose top-level session runs here. A task call's marker is
// dropped instead: its row belongs to the dead instance, so adoption ends
// it interrupted and tells its parent how to resume it.
func (c *coordinator) resumeStrandedMarkers(ctx context.Context, instanceID string, here func(sessionID string) bool) error {
	markers, err := c.restarts.store.Markers(ctx, instanceID)
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range markers {
		if !here(c.rootSession(ctx, m.SessionID)) {
			continue
		}
		if m.CallID != "" {
			errs = append(errs, c.restarts.store.DeleteMarker(ctx, m.ID))
			continue
		}
		errs = append(errs, c.resumeMarker(ctx, m))
	}
	return errors.Join(errs...)
}

// strandedHere reports whether this process, a host in dir, is the
// rightful one for the stranded work of the top-level session sessionID:
// the chief host for the chief session only, and a plain host for its
// directory's other sessions, since a resumed turn's tools run in its
// process's directory.
func (c *coordinator) strandedHere(ctx context.Context, dir, sessionID string) bool {
	if c.chiefMode() {
		return sessionID == c.chiefID()
	}
	sess, err := c.sessions.Get(ctx, sessionID)
	if err != nil || sess.ParentSessionID != "" || sess.WorkingDir != dir {
		return false
	}
	return session.RefuseChiefWrite(ctx, c.sessions, false, sessionID) == nil
}

// maxSessionDepth bounds rootSession's walk, in case of a parent cycle.
const maxSessionDepth = 16

// rootSession returns the top-level session above sessionID, or "" when
// one on the way can't be loaded.
func (c *coordinator) rootSession(ctx context.Context, sessionID string) string {
	for range maxSessionDepth {
		sess, err := c.sessions.Get(ctx, sessionID)
		if err != nil {
			return ""
		}
		if sess.ParentSessionID == "" {
			return sess.ID
		}
		sessionID = sess.ParentSessionID
	}
	return ""
}
