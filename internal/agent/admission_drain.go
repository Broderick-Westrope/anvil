package agent

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// DropCarried is the reason a queued prompt left the queue to be carried
// across a restart.
const DropCarried = "carried"

// ErrRefusedForRestart refuses a user's prompt that arrives after a drain's
// final carry: nothing carries it, so its sender must keep it.
var ErrRefusedForRestart = fmt.Errorf("anvil is about to restart, so send the prompt again once it's back: %w", ErrRestarting)

func (a *admission) heldByDrain(job submission) bool {
	return a.draining.Load() && job.done == nil
}

func (a *admission) startDrain() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.draining.Store(true)
	a.keepClaims = true
}

func (a *admission) endDrain() {
	type start struct {
		owner *submissionOwner
		job   submission
	}
	var starts []start
	a.mu.Lock()
	a.draining.Store(false)
	a.carried = false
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

type queuedPrompt struct {
	sessionID string
	itemID    string
	prompt    string
	input     QueuedInput
	paused    bool
}

// queuedPrompts lists the queued user prompts. With final, it also refuses
// any prompt submitted after it until the drain ends.
func (a *admission) queuedPrompts(final bool) []queuedPrompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.carried = a.carried || final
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
			prompts = append(prompts, queuedPrompt{
				sessionID: id, itemID: job.id, prompt: job.prompt, input: input,
				paused: a.pausedLocked(id) && !job.pastPause,
			})
		}
	}
	return prompts
}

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

func (a *admission) cancelRuns(cause error, pick func(*submissionOwner) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, owner := range a.owners {
		if pick(owner) {
			owner.cancelCause(cause)
		}
	}
}
