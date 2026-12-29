package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
)

type idleCompaction struct {
	cancel     context.CancelFunc
	timer      timerStopper
	composedAt time.Time
}

func (w *jobWaker) offerCompaction(ctx context.Context, runner wakeAgent, sessionID string) {
	w.mu.Lock()
	c := w.compactions[sessionID]
	if c == nil {
		c = &idleCompaction{}
		w.compactions[sessionID] = c
	}
	if c.cancel != nil || w.inflight[sessionID] || w.closed.Load() || w.presence.state(sessionID, w.now()).blocked {
		w.mu.Unlock()
		return
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	ctx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	composedAt := c.composedAt
	w.startRunLocked()
	w.mu.Unlock()

	go func() {
		defer w.endRun()
		defer cancel()
		defer context.AfterFunc(w.lifetime, cancel)()
		retry, err := runner.CompactWhenIdle(ctx, sessionID, composedAt)
		yielded := errors.Is(err, context.Canceled) && w.lifetime.Err() == nil
		if err != nil && !errors.Is(err, agent.ErrSessionBusy) && !errors.Is(err, context.Canceled) {
			slog.Error("Idle compaction failed", "session_id", sessionID, "error", err)
		}

		w.mu.Lock()
		c.cancel = nil
		switch {
		case !retry.IsZero() && !w.closed.Load():
			c.timer = w.afterFunc(retry.Sub(w.now()), func() { w.trigger(sessionID) })
		case !yielded && c.composedAt.IsZero():
			delete(w.compactions, sessionID)
		}
		w.mu.Unlock()
		if yielded {
			w.trigger(sessionID)
		}
	}()
}

// stopCompactionLocked cancels sessionID's compaction in flight, if any.
// w.mu must be held.
func (w *jobWaker) stopCompactionLocked(sessionID string) {
	if c := w.compactions[sessionID]; c != nil && c.cancel != nil {
		c.cancel()
	}
}

// composedLocked records that a client stopped composing in sessionID at
// now. w.mu must be held.
func (w *jobWaker) composedLocked(sessionID string, now time.Time) {
	c := w.compactions[sessionID]
	if c == nil {
		c = &idleCompaction{}
		w.compactions[sessionID] = c
	}
	c.composedAt = now
}

func (w *jobWaker) stopCompactionTimers() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.compactions {
		if c.timer != nil {
			c.timer.Stop()
			c.timer = nil
		}
	}
}
