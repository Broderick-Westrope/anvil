package remote

import (
	"log/slog"
	"maps"
	"slices"
	"sync"
)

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
// reported, and holds again each queue it held.
func (w *Workspace) reclaim() {
	w.claims.mu.Lock()
	if w.claims.presence != nil {
		_ = w.read("client.presence", w.claims.presence, nil)
	}
	w.claims.mu.Unlock()
	st := &w.held
	w.rehold(st.editHolds)
	w.rehold(st.dialogHolds)
}

// rehold takes a new hold for each of holds. A queue edit's hold comes
// back as a plain hold, which holds the queue the same way, since its
// prompt is already out of the queue.
func (w *Workspace) rehold(holds map[string]string) {
	st := &w.held
	st.mu.Lock()
	old := maps.Clone(holds)
	st.mu.Unlock()
	for _, sessionID := range slices.Sorted(maps.Keys(old)) {
		var got struct {
			HoldID string `json:"hold_id"`
		}
		if err := w.read("queue.hold", map[string]any{"session_id": sessionID}, &got); err != nil {
			slog.Warn("Failed to hold the attached queue again", "session", sessionID, "error", err)
			continue
		}
		if !st.replaceHold(holds, sessionID, old[sessionID], got.HoldID) {
			w.release(got.HoldID)
		}
	}
}
