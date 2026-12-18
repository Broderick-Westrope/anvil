package jobstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
)

// Runner is an Anvil process that runs sessions: its instance ID, pid and
// start token (StartToken; 0 when unknown).
type Runner struct {
	InstanceID string
	PID        int
	StartToken int64
}

// SessionRunners claims sessions for one process, so that a session runs
// in at most one process at a time.
type SessionRunners struct {
	q    db.Querier
	self Runner
	now  func() time.Time
}

// NewSessionRunners returns the claims of the process self.
func NewSessionRunners(q db.Querier, self Runner) *SessionRunners {
	return &SessionRunners{q: q, self: self, now: time.Now}
}

// claimTries bounds how often Claim retries after another process changed
// the session's claim between its reads and writes.
const claimTries = 3

// Claim claims sessionID for this process. It reports false, with the
// holder, when another live process holds it. A claim this process holds
// already is kept, and one whose process exited (InstanceDead) is taken
// over. The insert and the takeover are conditional, so two processes
// can't both win.
func (r *SessionRunners) Claim(ctx context.Context, sessionID string) (Runner, bool, error) {
	for range claimTries {
		n, err := r.q.InsertSessionRunner(ctx, db.InsertSessionRunnerParams{
			SessionID:  sessionID,
			InstanceID: r.self.InstanceID,
			Pid:        int64(r.self.PID),
			StartToken: r.self.StartToken,
			ClaimedAt:  r.now().UnixMilli(),
		})
		if err != nil {
			return Runner{}, false, fmt.Errorf("claim session %s: %w", sessionID, err)
		}
		if n == 1 {
			return r.self, true, nil
		}
		row, err := r.q.GetSessionRunner(ctx, sessionID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return Runner{}, false, fmt.Errorf("read claim on session %s: %w", sessionID, err)
		}
		holder := Runner{InstanceID: row.InstanceID, PID: int(row.Pid), StartToken: row.StartToken}
		if holder.InstanceID == r.self.InstanceID {
			return r.self, true, nil
		}
		if !InstanceDead(holder.InstanceID, holder.PID, holder.StartToken, HeartbeatUnknown, r.self.InstanceID) {
			return holder, false, nil
		}
		n, err = r.q.TakeOverSessionRunner(ctx, db.TakeOverSessionRunnerParams{
			InstanceID:    r.self.InstanceID,
			Pid:           int64(r.self.PID),
			StartToken:    r.self.StartToken,
			ClaimedAt:     r.now().UnixMilli(),
			SessionID:     sessionID,
			OldInstanceID: row.InstanceID,
			OldPid:        row.Pid,
			OldStartToken: row.StartToken,
		})
		if err != nil {
			return Runner{}, false, fmt.Errorf("take over claim on session %s: %w", sessionID, err)
		}
		if n == 1 {
			return r.self, true, nil
		}
	}
	return Runner{}, false, fmt.Errorf("claim session %s: claim kept changing under contention", sessionID)
}

// Release gives up this process's claim on sessionID; another process's
// claim stays.
func (r *SessionRunners) Release(ctx context.Context, sessionID string) error {
	err := r.q.DeleteSessionRunner(ctx, db.DeleteSessionRunnerParams{SessionID: sessionID, InstanceID: r.self.InstanceID})
	if err != nil {
		return fmt.Errorf("release session %s: %w", sessionID, err)
	}
	return nil
}

// Held lists, sorted, the sessions this instance claims in the database,
// such as those a process claimed before a restart's exec, which carries
// its instance ID over.
func (r *SessionRunners) Held(ctx context.Context) ([]string, error) {
	held, err := r.q.ListInstanceSessionRunners(ctx, r.self.InstanceID)
	if err != nil {
		return nil, fmt.Errorf("list sessions claimed by %s: %w", r.self.InstanceID, err)
	}
	return held, nil
}
