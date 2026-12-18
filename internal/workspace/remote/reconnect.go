package remote

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"
)

// The stream waits firstRetry before its first reconnect, doubling up to
// maxRetry, and slowRetry after the locator fails, which may mean a host
// that keeps crashing on start.
const (
	firstRetry = 250 * time.Millisecond
	maxRetry   = 5 * time.Second
	slowRetry  = 30 * time.Second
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
		"herdr_tab_id": os.Getenv("HERDR_TAB_ID"), "herdr_pane_id": os.Getenv("HERDR_PANE_ID"),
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

// HostConnection is news about the stream's connection to the host, sent
// to the TUI like the stream's other messages.
type HostConnection struct {
	State ConnectionState
	// Err says why the host can't be reached, for HostUnreachable.
	Err error
}

// HostRebuilt is news that the host came back from a restart running
// another build, BuildID; an attached window whose own binary changed too
// re-execs onto it.
type HostRebuilt struct{ BuildID string }

// ConnectionState is what happened to the stream's connection.
type ConnectionState int

const (
	// HostLost means the stream ended and the client is reconnecting.
	HostLost ConnectionState = iota
	// HostReconnected means a stream is back after HostLost.
	HostReconnected
	// HostUnreachable means the locator couldn't find or restart the host.
	HostUnreachable
)

// SetLocator sets how the stream finds the host again once it ends:
// locate returns the socket to reconnect to. Without one (or with nil),
// the stream reconnects to the socket it had.
func (w *Workspace) SetLocator(locate func(ctx context.Context) (string, error)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.locate = locate
}

// relocate points the client at the host the locator finds.
func (w *Workspace) relocate(ctx context.Context) error {
	w.mu.Lock()
	locate := w.locate
	w.mu.Unlock()
	if locate == nil {
		return nil
	}
	socket, err := locate(ctx)
	if err != nil {
		return err
	}
	w.c.SetSocket(socket)
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
