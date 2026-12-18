package app

import (
	"context"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/session"
)

const maxSessionDepth = 16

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
