package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

const (
	chiefCompactTokens = 120_000
	chiefCompactIdle   = 5 * time.Minute
	chiefCompactRetry  = 30 * time.Minute
	// chiefCompactRetryMax caps the doubling wait after failures in a row,
	// so a summary that can never succeed isn't bought every half hour.
	chiefCompactRetryMax = 4 * time.Hour
)

// chiefCompactionDue is when a chief whose last prompt was promptTokens and
// whose conversation last moved at last may compact, or false for never.
func chiefCompactionDue(promptTokens int64, last time.Time) (time.Time, bool) {
	if promptTokens < chiefCompactTokens || last.IsZero() {
		return time.Time{}, false
	}
	return last.Add(chiefCompactIdle), true
}

// CompactWhenIdle compacts the chief's session once it has sat idle long
// enough since the later of its last message and activeAt, when a client
// last stopped composing in it. It returns when to offer again, or the zero
// time when sessionID isn't the chief's or needs no compaction. The
// compaction yields: a prompt, admitted wake, hold or drain cancels it.
func (c *coordinator) CompactWhenIdle(ctx context.Context, sessionID string, activeAt time.Time) (time.Time, error) {
	if sessionID == "" || sessionID != c.chiefID() || c.cfg.Config().Options.DisableAutoSummarize {
		return time.Time{}, nil
	}
	sess, last, err := c.chiefLeaf(ctx, sessionID)
	if err != nil {
		return c.now().Add(chiefCompactRetry), err
	}
	if activeAt.After(last) {
		last = activeAt
	}
	due, ok := chiefCompactionDue(sess.PromptTokens, last)
	if !ok {
		return time.Time{}, nil
	}
	if notBefore, ok := c.compactHold.Get(sessionID); ok && notBefore.After(due) {
		due = notBefore
	}
	if c.now().Before(due) {
		return due, nil
	}

	slog.Info("Compacting the idle chief", "session_id", sessionID, "prompt_tokens", sess.PromptTokens)
	release, err := c.admit(ctx)
	if err == nil {
		_, err = c.admission.submit(ctx, sessionID, submission{exclusive: true, yields: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
			// A turn may have ended between the check above and the claim. A
			// failed load returns no leaf, so it stops here too.
			now, _, err := c.chiefLeaf(ctx, sessionID)
			if now.LeafMessageID != sess.LeafMessageID {
				return nil, err
			}
			return nil, c.summarizeOwned(ctx, sessionID)
		}})
		release()
	}
	slog.Info("Idle chief compaction ended", "session_id", sessionID, "error", err)
	failures, _ := c.compactFailures.Get(sessionID)
	retry, failures := compactRetryAt(err, failures, c.now())
	c.compactFailures.Set(sessionID, failures)
	if retry.IsZero() {
		c.compactHold.Del(sessionID)
	} else {
		c.compactHold.Set(sessionID, retry)
	}
	return retry, err
}

// chiefLeaf loads the chief's session and when its conversation last
// moved.
func (c *coordinator) chiefLeaf(ctx context.Context, sessionID string) (session.Session, time.Time, error) {
	sess, err := c.sessions.Get(ctx, sessionID)
	if err != nil {
		return session.Session{}, time.Time{}, fmt.Errorf("load chief session %s: %w", sessionID, err)
	}
	if sess.LeafMessageID == "" {
		return sess, time.Time{}, nil
	}
	leaf, err := c.messages.Get(ctx, sess.LeafMessageID)
	if err != nil {
		return session.Session{}, time.Time{}, fmt.Errorf("load chief leaf %s: %w", sess.LeafMessageID, err)
	}
	return sess, time.Unix(leaf.UpdatedAt, 0), nil
}

// compactRetryAt is when the next idle compaction may start after one
// ended with err, following failures failures in a row, or the zero time
// when nothing holds it back; and the failures in a row counting this one.
func compactRetryAt(err error, failures int, now time.Time) (time.Time, int) {
	switch {
	case err == nil, errors.Is(err, ErrSessionBusy):
		return time.Time{}, 0
	case errors.Is(err, context.Canceled):
		return now.Add(chiefCompactIdle), 0
	}
	wait := chiefCompactRetry
	for range failures {
		wait = min(2*wait, chiefCompactRetryMax)
	}
	return now.Add(wait), failures + 1
}
