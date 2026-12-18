package agent

import (
	"context"
	"slices"
	"time"
)

// DropCarried is the reason a queued prompt left the queue to be carried
// across a restart.
const DropCarried = "carried"

// heldByDrain reports whether the drain keeps job from starting: any work
// but an awaited submission, such as a task call's child run, which its
// caller's step waits on. The caller holds a.mu.
func (a *admission) heldByDrain(job submission) bool {
	return a.draining.Load() && job.done == nil
}

// startDrain sets the drain flag.
func (a *admission) startDrain() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.draining.Store(true)
	a.keepClaims = true
}

// endDrain clears the drain flag and starts the work queued on idle
// sessions meanwhile.
func (a *admission) endDrain() {
	type start struct {
		owner *submissionOwner
		job   submission
	}
	var starts []start
	a.mu.Lock()
	a.draining.Store(false)
	var ids []string
	for id := range a.queues {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if job, owner := a.startable(id); owner != nil {
			starts = append(starts, start{owner: owner, job: job})
		}
	}
	a.mu.Unlock()
	a.flushNotes()
	for _, s := range starts {
		a.start(s.owner, s.job)
	}
}

// queuedPrompt is a user prompt queued on a session, as a drain carries
// it.
type queuedPrompt struct {
	sessionID string
	itemID    string
	prompt    string
	input     QueuedInput
}

// queuedPrompts lists every session's queued user prompts, sessions in
// ID order and each session's in run order.
func (a *admission) queuedPrompts() []queuedPrompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	var ids []string
	for id := range a.queues {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var prompts []queuedPrompt
	for _, id := range ids {
		for _, job := range a.queues[id] {
			if !job.isUserPrompt() {
				continue
			}
			input := job.input
			input.Attachments = slices.Clone(input.Attachments)
			input.Skills = slices.Clone(input.Skills)
			prompts = append(prompts, queuedPrompt{sessionID: id, itemID: job.id, prompt: job.prompt, input: input})
		}
	}
	return prompts
}

// dropCarried removes the carried prompts from their queues. A prompt
// that has left its queue since is skipped.
func (a *admission) dropCarried(prompts []queuedPrompt) {
	defer a.flushNotes()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range prompts {
		if _, err := a.take(p.sessionID, p.itemID, DropCarried); err == nil {
			a.tidy(p.sessionID)
		}
	}
}

// waitIdle waits up to d for no run to be in flight, and reports whether
// none is.
func (a *admission) waitIdle(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		a.mu.Lock()
		if len(a.owners) == 0 {
			a.mu.Unlock()
			return true
		}
		if a.ownerGone == nil {
			a.ownerGone = make(chan struct{})
		}
		gone := a.ownerGone
		a.mu.Unlock()
		select {
		case <-gone:
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// cancelRuns cancels, with cause, the runs in flight that pick chooses.
func (a *admission) cancelRuns(cause error, pick func(*submissionOwner) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, owner := range a.owners {
		if pick(owner) {
			owner.cancelCause(cause)
		}
	}
}
