package app

import (
	"context"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/session"
)

func SessionRoots(sessions session.Service) func(ctx context.Context, sessionID string) string {
	var mu sync.Mutex
	parents := make(map[string]string)
	parentOf := func(ctx context.Context, sessionID string) (string, error) {
		mu.Lock()
		parent, ok := parents[sessionID]
		mu.Unlock()
		if ok {
			return parent, nil
		}
		s, err := sessions.Get(ctx, sessionID)
		if err != nil {
			return "", err
		}
		mu.Lock()
		parents[sessionID] = s.ParentSessionID
		mu.Unlock()
		return s.ParentSessionID, nil
	}
	return func(ctx context.Context, sessionID string) string {
		return session.RootOf(ctx, parentOf, sessionID)
	}
}
