package agent

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"charm.land/fantasy"
	"github.com/google/uuid"

	toolsmcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

var errRestartCancelled = errors.New("cancelled for an Anvil restart")

const (
	restartInterruptedToolResult = "Interrupted by an Anvil restart"
	restartCancelledTitle        = "Stopped for an Anvil restart"
	restartDroppedTitle          = "Dropped after an Anvil restart"
	// DefaultDrainDeadline is how long a drain lets turns finish their
	// step before cancelling them.
	DefaultDrainDeadline = 2 * time.Minute
	compactionCap        = 5 * time.Minute
	drainUnwindWait      = 5 * time.Second
	maxResumeAttempts    = 3
	maxCarryAge          = 24 * time.Hour
	restartContinueText  = "Anvil restarted for an update; continue where you left off."
	restartedCallText    = "The subagent was stopped by an Anvil restart before it finished. Resume it with `task` and this subagent_id once Anvil is back."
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

type restarts struct {
	store        *restart.Store
	self         jobstore.Runner
	strandedMu   sync.Mutex
	resumed      sync.Map
	stoppedCalls sync.Map
	now          func() time.Time
}

// saveMarker saves m and records its call as stopped, so the drain waits
// for the call to let go of its subagent; every marker save goes through
// it. A marker the table refuses is held in memory, which fails the drain,
// so the turn resumes in this process.
func (r *restarts) saveMarker(ctx context.Context, m restart.Marker) {
	_ = r.store.SaveMarker(context.WithoutCancel(ctx), m)
	r.stoppedCalls.Store(m.CallID, struct{}{})
}

func (r *restarts) expired(createdAt time.Time) bool {
	now := time.Now
	if r.now != nil {
		now = r.now
	}
	return now().Sub(createdAt) > maxCarryAge
}

// WithRestarts keeps the resume markers and carried prompts, steers and
// grants of a restart in store, as the process self. Without it, a drain
// still stops turns but keeps nothing for ResumeAfterRestart.
func WithRestarts(store *restart.Store, self jobstore.Runner) CoordinatorOption {
	return func(c *coordinator) { c.restarts = &restarts{store: store, self: self} }
}

func restartCancelled(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errRestartCancelled)
}

func (a *sessionAgent) stopForRestart(ctx context.Context, t *turn) error {
	if a.restarts == nil {
		return ErrRestarting
	}
	var callID string
	var closeLead bool
	var lastQuestion int64
	if lease := t.call.steering; lease != nil {
		callID = lease.callID
		closeLead = lease.closeLead
		lastQuestion = lease.lastQuestion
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
		CloseLead:        closeLead,
		LastQuestion:     lastQuestion,
	}
	if t.assistant != nil {
		m.AssistantMessageID = t.assistant.ID
	}
	if owner, ok := ctx.Value(ownerKey{}).(*submissionOwner); ok {
		m.TurnID = owner.turnID
		m.UserTurn = owner.userTurn
		m.Unwatched = owner.unwatched
		m.ContinuesUserTurn = owner.continuesUserTurn
	}
	a.restarts.saveMarker(ctx, m)
	if len(m.DeferredCalls) == 0 {
		return ErrRestarting
	}
	stop := &deferringStop{}
	for _, call := range m.DeferredCalls {
		stop.toolCallIDs = append(stop.toolCallIDs, call.ToolCallID)
	}
	return stop
}

type deferringStop struct {
	toolCallIDs []string
}

func (s *deferringStop) Error() string { return ErrRestarting.Error() }

func (s *deferringStop) Unwrap() error { return ErrRestarting }

func deferredToolCallIDs(err error) []string {
	var stop *deferringStop
	if errors.As(err, &stop) {
		return stop.toolCallIDs
	}
	return nil
}

func (c *coordinator) Drain(ctx context.Context, deadline time.Duration, opts DrainOptions) error {
	run, first := c.drains.join(deadline, opts)
	if !first {
		var grantsErr error
		if opts.GrantsFirst && run.takeGrants() {
			grantsErr = c.carryGrants(ctx)
		}
		return errors.Join(grantsErr, run.wait())
	}
	err := c.drain(ctx, run, opts)
	run.finish(err)
	return err
}

type drainOnce struct {
	mu  sync.Mutex
	run *drainRun
}

func (d *drainOnce) join(deadline time.Duration, opts DrainOptions) (*drainRun, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.run != nil {
		d.run.tighten(deadline, opts)
		return d.run, false
	}
	d.run = newDrainRun(deadline, opts)
	return d.run, true
}

func (d *drainOnce) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.run = nil
}

type drainRun struct {
	mu            sync.Mutex
	started       time.Time
	deadline      time.Time
	noExtension   bool
	grantsCarried bool
	changed       chan struct{}
	done          chan struct{}
	err           error
}

func newDrainRun(deadline time.Duration, opts DrainOptions) *drainRun {
	now := time.Now()
	return &drainRun{
		started: now, deadline: now.Add(deadline), noExtension: opts.NoCompactionExtension,
		grantsCarried: opts.GrantsFirst, changed: make(chan struct{}), done: make(chan struct{}),
	}
}

func (r *drainRun) wait() error {
	<-r.done
	return r.err
}

func (r *drainRun) finish(err error) {
	r.err = err
	close(r.done)
}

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

func (r *drainRun) takeGrants() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.grantsCarried {
		return false
	}
	r.grantsCarried = true
	return true
}

func (r *drainRun) state() (deadline time.Time, extend bool, changed <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deadline, !r.noExtension, r.changed
}

func (c *coordinator) drain(ctx context.Context, run *drainRun, opts DrainOptions) error {
	if c.restarts != nil {
		c.restarts.stoppedCalls.Clear()
	}
	c.admission.startDrain()
	if deferrer, ok := c.permissions.(permission.Deferrer); ok {
		deferrer.DeferPrompts()
	}
	if opts.AtStart != nil {
		opts.AtStart()
	}
	carryErr := c.carryPrompts(ctx, false)
	if opts.GrantsFirst {
		carryErr = errors.Join(carryErr, c.carryGrants(ctx))
	}
	c.waitForTurns(ctx, run)
	c.waitStoppedCalls(ctx)
	if run.takeGrants() {
		carryErr = errors.Join(carryErr, c.carryGrants(ctx))
	}
	return errors.Join(carryErr, c.carryPrompts(ctx, true), c.carrySteers(ctx), c.carryFollowUps(ctx), c.heldMarkers(ctx))
}

// heldMarkers writes the markers held in memory, from this drain or an
// earlier one, and fails the drain when any stay there, so the restart
// resumes their turns in place rather than exec without them.
func (c *coordinator) heldMarkers(ctx context.Context) error {
	if c.restarts == nil {
		return nil
	}
	n, err := c.restarts.store.FlushHeld(context.WithoutCancel(ctx))
	if n == 0 {
		return nil
	}
	return fmt.Errorf("couldn't save the resume markers of %d stopped turns, so they resume in this process: %w", n, err)
}

func (c *coordinator) waitForTurns(ctx context.Context, run *drainRun) {
	c.admission.cancelRuns(errRestartCancelled, func(o *submissionOwner) bool { return o.yields })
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

// waitStoppedCalls waits up to drainUnwindWait for the background calls
// the drain stopped to let go of their subagents, so a resume in this
// process after an abandoned restart can take them. Calls that stop while
// it waits are waited for too.
func (c *coordinator) waitStoppedCalls(ctx context.Context) {
	if c.restarts == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, drainUnwindWait)
	defer cancel()
	for {
		var stopped []string
		c.restarts.stoppedCalls.Range(func(id, _ any) bool {
			c.restarts.stoppedCalls.Delete(id)
			stopped = append(stopped, id.(string))
			return true
		})
		if len(stopped) == 0 {
			return
		}
		for _, id := range c.background.waitEnded(ctx, stopped) {
			slog.Warn("A background call the restart stopped still holds its subagent; resuming it in this process may fail", "call", id)
		}
	}
}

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

func (c *coordinator) carryPrompts(ctx context.Context, final bool) error {
	if c.restarts == nil {
		return nil
	}
	queued := c.admission.queuedPrompts(final)
	if len(queued) == 0 {
		return nil
	}
	prompts := make([]restart.Prompt, 0, len(queued))
	for _, q := range queued {
		prompts = append(prompts, restart.Prompt{
			SessionID: q.sessionID, Prompt: q.prompt, Text: q.input.Text,
			Attachments: q.input.Attachments, Skills: q.input.Skills, Paused: q.paused,
		})
	}
	if err := c.restarts.store.CarryPrompts(context.WithoutCancel(ctx), c.restarts.self, prompts); err != nil {
		return err
	}
	c.admission.dropCarried(queued)
	return nil
}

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

func (c *coordinator) carryFollowUps(ctx context.Context) error {
	if c.restarts == nil {
		return nil
	}
	c.unreadMu.Lock()
	defer c.unreadMu.Unlock()
	if len(c.unread) == 0 {
		return nil
	}
	var followUps []restart.FollowUps
	for _, childID := range slices.Sorted(maps.Keys(c.unread)) {
		followUps = append(followUps, restart.FollowUps{SessionID: childID, Texts: c.unread[childID]})
	}
	if err := c.restarts.store.CarryFollowUps(context.WithoutCancel(ctx), c.restarts.self, followUps); err != nil {
		return err
	}
	clear(c.unread)
	return nil
}

func (c *coordinator) restoreFollowUps(ctx context.Context, instanceID string, here func(sessionID string) bool) error {
	followUps, err := c.restarts.store.TakeFollowUps(ctx, instanceID, func(childID string) bool {
		return here(session.RootOf(ctx, c.parentOf, childID)) || c.sessionGone(ctx, childID)
	})
	for _, f := range followUps {
		if here(session.RootOf(ctx, c.parentOf, f.SessionID)) {
			c.keepUnread(f.SessionID, f.Texts)
		}
	}
	return err
}

type grantCarrier interface {
	ExportSessionGrants() []permission.SessionGrants
	ImportSessionGrants(grants []permission.SessionGrants)
}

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

func (c *coordinator) ResumeAfterRestart(ctx context.Context) error {
	c.drains.reset()
	keepErr := c.admission.keepAllClaims(ctx)
	defer c.admission.releaseKept()
	if c.restarts == nil {
		c.endDrain()
		return keepErr
	}
	self := c.restarts.self.InstanceID
	everywhere := func(string) bool { return true }
	resumeErr := errors.Join(c.restoreGrants(ctx, self, everywhere), c.restoreSteers(ctx, self, everywhere),
		c.restoreFollowUps(ctx, self, everywhere), c.resumeMarkers(ctx, self, everywhere))
	c.endDrain()
	return errors.Join(keepErr, resumeErr, c.restorePrompts(ctx, self, everywhere))
}

func (c *coordinator) endDrain() {
	if deferrer, ok := c.permissions.(permission.Deferrer); ok {
		deferrer.ResumePrompts()
	}
	c.admission.endDrain()
	if c.onIdle != nil {
		c.onIdle("")
	}
}

func (c *coordinator) restoreGrants(ctx context.Context, instanceID string, here func(sessionID string) bool) error {
	grants, err := c.restarts.store.TakeGrants(ctx, instanceID, func(sessionID string) bool {
		return here(session.RootOf(ctx, c.parentOf, sessionID)) || c.sessionGone(ctx, sessionID)
	})
	if err != nil {
		return err
	}
	carrier, ok := c.permissions.(grantCarrier)
	if !ok || len(grants) == 0 {
		return nil
	}
	imported := make([]permission.SessionGrants, 0, len(grants))
	for _, g := range grants {
		if here(session.RootOf(ctx, c.parentOf, g.SessionID)) {
			imported = append(imported, permission.SessionGrants(g))
		}
	}
	carrier.ImportSessionGrants(imported)
	return nil
}

func (c *coordinator) restoreSteers(ctx context.Context, instanceID string, here func(sessionID string) bool) error {
	steers, err := c.restarts.store.TakeSteers(ctx, instanceID, func(sessionID string) bool {
		return here(sessionID) || c.sessionGone(ctx, sessionID)
	})
	if err != nil {
		return err
	}
	for _, st := range steers {
		if !here(st.RootSessionID) {
			continue
		}
		c.returnSteers(SubagentSteersReturned{
			ID: uuid.NewString(), RootSessionID: st.RootSessionID, SessionID: st.SessionID,
			Steers: st.Steers, Reason: st.Reason, Client: st.Client,
		})
	}
	return nil
}

func (c *coordinator) restorePrompts(ctx context.Context, instanceID string, here func(sessionID string) bool) error {
	prompts, err := c.restarts.store.Prompts(ctx, instanceID)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range prompts {
		if c.sessionGone(ctx, p.SessionID) {
			errs = append(errs, c.restarts.store.DeleteCarried(ctx, p.ID))
			continue
		}
		if !here(p.SessionID) {
			continue
		}
		if c.restarts.expired(p.CreatedAt) {
			c.reportDropped(ctx, p.SessionID, fmt.Errorf("the prompt %q a restart carried is over a day old, so Anvil dropped it; send it again", p.Text))
			errs = append(errs, c.restarts.store.DeleteCarried(ctx, p.ID))
			continue
		}
		attempts, err := c.restarts.store.AttemptCarried(ctx, p.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if attempts > maxResumeAttempts {
			c.reportDropped(ctx, p.SessionID, fmt.Errorf("anvil couldn't restore the prompt %q a restart carried after %d attempts; send it again", p.Text, maxResumeAttempts))
			errs = append(errs, c.restarts.store.DeleteCarried(ctx, p.ID))
			continue
		}
		input := QueuedInput{Text: p.Text, Attachments: p.Attachments, Skills: p.Skills, Untyped: true}
		if _, err := c.submitInput(c.lifetime, p.SessionID, p.Prompt, input, p.Paused); err != nil {
			if errors.Is(err, ErrWrongHost) {
				errs = append(errs, c.restarts.store.RefundCarried(ctx, p.ID))
			}
			errs = append(errs, fmt.Errorf("restore a prompt carried for session %s: %w", p.SessionID, err))
			continue
		}
		errs = append(errs, c.restarts.store.DeleteCarried(ctx, p.ID))
	}
	return errors.Join(errs...)
}

func (c *coordinator) resumeMarkers(ctx context.Context, instanceID string, here func(sessionID string) bool) error {
	// Markers the store holds in memory come back even when reading the
	// rest fails, and still resume.
	markers, err := c.restarts.store.Markers(ctx, instanceID)
	errs := []error{err}
	for _, m := range markers {
		if _, ok := c.restarts.resumed.Load(m.ID); ok {
			continue
		}
		switch {
		case c.sessionGone(ctx, m.SessionID):
			errs = append(errs, c.restarts.store.DeleteMarker(ctx, m.ID))
		case !here(session.RootOf(ctx, c.parentOf, m.SessionID)):
		case c.restarts.expired(m.CreatedAt):
			c.reportDropped(ctx, m.SessionID, errors.New("the turn Anvil stopped for a restart is over a day old, so it won't resume; send a message to carry on"))
			errs = append(errs, c.restarts.store.DeleteMarker(ctx, m.ID))
		default:
			errs = append(errs, c.resumeMarker(ctx, m))
		}
	}
	return errors.Join(errs...)
}

// reportDropped tells the session's transcript, not just whoever is
// listening now, since a restart reports before any client reconnects.
func (c *coordinator) reportDropped(ctx context.Context, sessionID string, err error) {
	var msg message.Message
	msg.AddFinish(message.FinishReasonError, restartDroppedTitle, err.Error())
	_, writeErr := c.messages.AppendToLeaf(context.WithoutCancel(ctx), sessionID, message.CreateMessageParams{Role: message.Assistant, Parts: msg.Parts})
	if writeErr != nil {
		slog.Warn("Failed to record work a restart dropped in its session", "session", sessionID, "error", writeErr)
	}
	c.publishRunFailed(ctx, sessionID, err)
}

func (c *coordinator) sessionGone(ctx context.Context, sessionID string) bool {
	_, err := c.sessions.Get(ctx, sessionID)
	return errors.Is(err, sql.ErrNoRows)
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
		c.reportDropped(ctx, m.SessionID, fmt.Errorf("anvil couldn't resume the turn a restart stopped after %d attempts; send a message to carry on", maxResumeAttempts))
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	sess, err := c.sessions.Get(ctx, m.SessionID)
	if err != nil || sess.ParentSessionID != "" {
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	if sess.LeafMessageID != m.LeafMessageID {
		c.reportDropped(ctx, m.SessionID, errors.New("the conversation moved on while Anvil restarted, so the turn it stopped won't resume; send a message to carry on"))
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	if _, err := c.admission.submitDetached(c.lifetime, m.SessionID, c.resumeSubmission(m)); err != nil {
		var refundErr error
		if errors.Is(err, ErrWrongHost) {
			refundErr = c.restarts.store.RefundAttempt(ctx, m.ID)
		}
		return errors.Join(refundErr, fmt.Errorf("resume turn %s of session %s: %w", m.TurnID, m.SessionID, err))
	}
	c.restarts.resumed.Store(m.ID, struct{}{})
	return nil
}

func (c *coordinator) settleCallMarker(ctx context.Context, m restart.Marker) error {
	call, err := c.sessions.GetSubagentCall(ctx, m.CallID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	case err != nil:
		return fmt.Errorf("look up task call %s: %w", m.CallID, err)
	case !call.Background:
		return nil
	case call.State != session.SubagentCallRunning:
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	held, err := c.holdsCall(ctx, call)
	if err != nil {
		return err
	}
	if !held {
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	attempts, err := c.restarts.store.Attempt(ctx, m.ID)
	if err != nil {
		return err
	}
	if attempts > maxResumeAttempts {
		slog.Warn("Gave up continuing a background task call a restart stopped; it ends interrupted", "call", call.ID)
		return c.restarts.store.DeleteMarker(ctx, m.ID)
	}
	if err := c.continueBackgroundCall(ctx, call, m); err != nil {
		return fmt.Errorf("continue background task call %s: %w", call.ID, err)
	}
	c.restarts.resumed.Store(m.ID, struct{}{})
	return nil
}

func (c *coordinator) holdsCall(ctx context.Context, call session.SubagentCall) (bool, error) {
	if call.InstanceID == c.instanceID {
		return true, nil
	}
	if !jobstore.InstanceDead(call.InstanceID, call.Pid, call.InstanceStartToken, jobstore.HeartbeatUnknown, c.instanceID) {
		return false, nil
	}
	won, err := c.sessions.TakeOverBackgroundSubagentCall(ctx, call.ID, call.InstanceID, session.SubagentCall{
		InstanceID: c.instanceID, Pid: os.Getpid(), InstanceStartToken: jobstore.SelfStartToken,
	})
	if err != nil {
		return false, fmt.Errorf("take over background task call %s: %w", call.ID, err)
	}
	return won, nil
}

func (c *coordinator) resumeSubmission(m restart.Marker) submission {
	return submission{
		prompt:            restartContinueText,
		continuation:      true,
		continuesUserTurn: m.UserTurn,
		resumes:           m.TurnID,
		run: func(ctx context.Context) (*fantasy.AgentResult, error) {
			result, err := c.resumeOwned(ctx, m)
			// A drain that stops it again leaves a newer marker in its place.
			if err == nil || errors.Is(err, ErrRestarting) {
				c.restarts.spend(ctx, m)
			}
			c.reportFailure(ctx, m.SessionID, err)
			return result, err
		},
	}
}

func (r *restarts) spend(ctx context.Context, m restart.Marker) {
	if r == nil || m.ID == 0 {
		return
	}
	if err := r.store.DeleteMarker(context.WithoutCancel(ctx), m.ID); err != nil {
		slog.Warn("Failed to delete a resumed turn's marker; the next start drops it", "session", m.SessionID, "error", err)
	}
}

func (c *coordinator) resumeOwned(ctx context.Context, m restart.Marker) (*fantasy.AgentResult, error) {
	goOn := true
	if m.DueToCompact && len(m.DeferredCalls) > 0 {
		if err := toolsmcp.WaitForInit(ctx); err != nil {
			return nil, err
		}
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
	everywhere := func(string) bool { return true }
	_, err = c.restarts.store.TakeSteers(ctx, self, everywhere)
	errs = append(errs, err)
	_, err = c.restarts.store.TakeGrants(ctx, self, everywhere)
	errs = append(errs, err)
	_, err = c.restarts.store.TakeFollowUps(ctx, self, everywhere)
	errs = append(errs, err)
	slices.Sort(dropped)
	for _, sessionID := range slices.Compact(dropped) {
		c.reportDropped(ctx, sessionID, fmt.Errorf("%s, so the turn or prompt Anvil stopped won't resume", why))
	}
	c.admission.releaseKept()
	return errors.Join(errs...)
}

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

func newEpoch() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (c *coordinator) ResumeStranded(ctx context.Context, dir string) error {
	if c.restarts == nil {
		return nil
	}
	c.restarts.strandedMu.Lock()
	defer c.restarts.strandedMu.Unlock()
	dead, err := c.deadOwners(ctx)
	if err != nil {
		return err
	}
	return c.recoverStranded(ctx, dead, func(sessionID string) bool {
		return c.strandedHere(ctx, sessionID, func(sess session.Session) bool { return sess.InDir(dir) })
	})
}

func (c *coordinator) ResumeStrandedSession(ctx context.Context, sessionID string) error {
	if c.restarts == nil || !c.strandedHere(ctx, sessionID, func(session.Session) bool { return true }) {
		return nil
	}
	c.restarts.strandedMu.Lock()
	defer c.restarts.strandedMu.Unlock()
	dead, err := c.deadOwners(ctx)
	if err != nil || len(dead) == 0 {
		return err
	}
	claimed, err := c.admission.claimRunner(ctx, sessionID)
	if errors.Is(err, ErrWrongHost) {
		return nil
	}
	if err != nil {
		return err
	}
	defer claimed()
	return c.recoverStranded(ctx, dead, func(id string) bool { return id == sessionID })
}

func (c *coordinator) resumeStrandedBefore(ctx context.Context, sessionID string) {
	if err := c.ResumeStrandedSession(ctx, sessionID); err != nil {
		slog.Warn("Failed to recover work a dead Anvil process left in the session", "session", sessionID, "error", err)
	}
}

func (c *coordinator) deadOwners(ctx context.Context) ([]string, error) {
	owners, err := c.restarts.store.Owners(ctx)
	if err != nil {
		return nil, err
	}
	var dead []string
	for _, o := range owners {
		if o.InstanceID != c.restarts.self.InstanceID && jobstore.InstanceDead(o.InstanceID, o.PID, o.StartToken, jobstore.HeartbeatUnknown, c.restarts.self.InstanceID) {
			dead = append(dead, o.InstanceID)
		}
	}
	return dead, nil
}

func (c *coordinator) recoverStranded(ctx context.Context, dead []string, here func(sessionID string) bool) error {
	var errs []error
	for _, instanceID := range dead {
		errs = append(errs,
			c.restoreGrants(ctx, instanceID, here), c.restoreSteers(ctx, instanceID, here), c.restoreFollowUps(ctx, instanceID, here),
			c.resumeMarkers(ctx, instanceID, here), c.restorePrompts(ctx, instanceID, here))
	}
	return errors.Join(errs...)
}

func (c *coordinator) strandedHere(ctx context.Context, sessionID string, inDir func(session.Session) bool) bool {
	if c.chiefMode() {
		return sessionID == c.chiefID()
	}
	sess, err := c.sessions.Get(ctx, sessionID)
	if err != nil || sess.ParentSessionID != "" || !inDir(sess) {
		return false
	}
	return session.RefuseChiefWrite(ctx, c.sessions, false, sessionID) == nil
}

func (c *coordinator) parentOf(ctx context.Context, sessionID string) (string, error) {
	sess, err := c.sessions.Get(ctx, sessionID)
	return sess.ParentSessionID, err
}
