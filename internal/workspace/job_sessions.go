package workspace

import (
	"context"
	"slices"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

// sessionAncestry resolves whether a job's owning session descends from a
// given session. Parent links never change once a session exists, so
// resolved chains are cached for the life of the process.
type sessionAncestry struct {
	parentOf func(ctx context.Context, sessionID string) (string, error)

	mu      sync.Mutex
	parents map[string]string
}

func newSessionAncestry(parentOf func(ctx context.Context, sessionID string) (string, error)) *sessionAncestry {
	return &sessionAncestry{parentOf: parentOf, parents: make(map[string]string)}
}

// parent returns sessionID's parent, or "" for a root session. Lookup
// failures are not cached so a session that isn't saved yet is retried.
func (a *sessionAncestry) parent(ctx context.Context, sessionID string) (string, error) {
	a.mu.Lock()
	parentID, ok := a.parents[sessionID]
	a.mu.Unlock()
	if ok {
		return parentID, nil
	}

	parentID, err := a.parentOf(ctx, sessionID)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	a.parents[sessionID] = parentID
	a.mu.Unlock()
	return parentID, nil
}

// descendsFrom reports whether sessionID is rootID or one of its
// descendants.
func (a *sessionAncestry) descendsFrom(ctx context.Context, sessionID, rootID string) bool {
	return sessionID == rootID || slices.Contains(a.ancestors(ctx, sessionID), rootID)
}

// filterSessionTreeJobs keeps the jobs owned by rootID or a descendant
// session, preserving the input order.
func (a *sessionAncestry) filterSessionTreeJobs(ctx context.Context, jobs []shell.JobInfo, rootID string) []shell.JobInfo {
	var out []shell.JobInfo
	for _, job := range jobs {
		if a.descendsFrom(ctx, job.SessionID, rootID) {
			out = append(out, job)
		}
	}
	return out
}

func (a *sessionAncestry) ancestors(ctx context.Context, sessionID string) []string {
	return session.Ancestors(ctx, a.parent, sessionID)
}
