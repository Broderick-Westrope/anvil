package agent

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/restart"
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
	// restartedCallText is the result of a foreground task call whose
	// child a restart stopped.
	restartedCallText = "The subagent was stopped by an Anvil restart before it finished. Resume it with `task` and this subagent_id once Anvil is back."
)

// DrainOptions tunes a drain.
type DrainOptions struct {
	// NoCompactionExtension cancels a running compaction at the deadline
	// like any turn, for a stop that can't wait, such as on SIGTERM.
	NoCompactionExtension bool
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

// stopForRestart writes the resume marker of t, which a restart stopped,
// and returns ErrRestarting. Only top-level turns and task calls' child
// turns get one; other subagent runs are rerun by their callers.
func (a *sessionAgent) stopForRestart(ctx context.Context, t *turn, lastStepFinished, dueToCompact bool) error {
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
		LastStepFinished: lastStepFinished,
		DueToCompact:     dueToCompact,
		AgentType:        a.agentName,
		Provider:         t.largeModel.ModelCfg.Provider,
		Model:            t.largeModel.ModelCfg.Model,
		Wake:             t.call.wake,
		HarnessPrompt:    t.call.harnessPrompt,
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
	return ErrRestarting
}

// Drain implements Coordinator.
func (c *coordinator) Drain(ctx context.Context, deadline time.Duration, opts DrainOptions) error {
	c.admission.startDrain()
	carryErr := c.carryPrompts(ctx)
	c.waitForTurns(ctx, deadline, opts)
	return errors.Join(carryErr, c.carryPrompts(ctx))
}

// waitForTurns waits for running turns to stop after their step, and
// cancels those still running at deadline; a compaction gets until
// compactionCap unless opts says otherwise.
func (c *coordinator) waitForTurns(ctx context.Context, deadline time.Duration, opts DrainOptions) {
	if c.admission.waitIdle(ctx, deadline) {
		return
	}
	c.admission.cancelRuns(errRestartCancelled, func(o *submissionOwner) bool {
		return opts.NoCompactionExtension || !o.compacting.Load()
	})
	if !opts.NoCompactionExtension && !c.admission.waitIdle(ctx, compactionCap-deadline) {
		c.admission.cancelRuns(errRestartCancelled, func(*submissionOwner) bool { return true })
	}
	c.admission.waitIdle(ctx, drainUnwindWait)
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
