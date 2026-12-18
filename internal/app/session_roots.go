package app

import (
	"context"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/session"
)

// maxSessionDepth bounds the parent walk so a corrupt parent chain can't
// loop forever.
const maxSessionDepth = 16

// SessionRoots returns what finds a session's root session through
// sessions, or "" when a lookup fails. Parent links never change once a
// session exists, so each one is looked up once.
func SessionRoots(sessions session.Service) func(ctx context.Context, sessionID string) string {
	var mu sync.Mutex
	parents := make(map[string]string)
	return func(ctx context.Context, sessionID string) string {
		current := sessionID
		for range maxSessionDepth {
			mu.Lock()
			parent, ok := parents[current]
			mu.Unlock()
			if !ok {
				s, err := sessions.Get(ctx, current)
				if err != nil {
					return ""
				}
				parent = s.ParentSessionID
				mu.Lock()
				parents[current] = parent
				mu.Unlock()
			}
			if parent == "" {
				return current
			}
			current = parent
		}
		return ""
	}
}
