package session

import "context"

// maxDepth bounds a walk up the parent chain so a corrupt chain can't
// loop forever.
const maxDepth = 16

// ParentOf returns a session's parent, or "" for a top-level session.
type ParentOf func(ctx context.Context, sessionID string) (string, error)

// RootOf returns the top-level session sessionID descends from, itself
// when it's top-level, or "" when its chain can't be read to the top.
func RootOf(ctx context.Context, parentOf ParentOf, sessionID string) string {
	ancestors, ok := walkUp(ctx, parentOf, sessionID)
	if !ok {
		return ""
	}
	if len(ancestors) == 0 {
		return sessionID
	}
	return ancestors[len(ancestors)-1]
}

// Ancestors returns sessionID's ancestors, nearest first, as far up the
// chain as can be read.
func Ancestors(ctx context.Context, parentOf ParentOf, sessionID string) []string {
	ancestors, _ := walkUp(ctx, parentOf, sessionID)
	return ancestors
}

func walkUp(ctx context.Context, parentOf ParentOf, sessionID string) ([]string, bool) {
	var ancestors []string
	current := sessionID
	for range maxDepth {
		parent, err := parentOf(ctx, current)
		if err != nil {
			return ancestors, false
		}
		if parent == "" {
			return ancestors, true
		}
		ancestors = append(ancestors, parent)
		current = parent
	}
	return ancestors, false
}
