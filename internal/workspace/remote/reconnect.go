package remote

import "sync"

// claims are what this client told the host about itself, which the host
// forgets once the client's last stream closes, so the client tells it
// again when the stream reconnects.
type claims struct {
	// mu orders presence reports, so a re-sent report can't overtake a
	// newer one.
	mu       sync.Mutex
	presence map[string]any
}

// SetComposerState reports this client's presence for a session.
func (w *Workspace) SetComposerState(sessionID string, open, hasDraft, navigating bool) {
	w.claims.mu.Lock()
	defer w.claims.mu.Unlock()
	w.claims.presence = map[string]any{
		"session_id": sessionID, "open": open, "has_draft": hasDraft, "navigating": navigating,
	}
	_ = w.read("client.presence", w.claims.presence, nil)
}

// reclaim tells a host that has forgotten this client what it last
// reported.
func (w *Workspace) reclaim() {
	w.claims.mu.Lock()
	defer w.claims.mu.Unlock()
	if w.claims.presence != nil {
		_ = w.read("client.presence", w.claims.presence, nil)
	}
}
