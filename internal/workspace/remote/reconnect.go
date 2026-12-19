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

const (
	firstRetry = 250 * time.Millisecond
	maxRetry   = 5 * time.Second
	slowRetry  = 30 * time.Second
)

type claims struct {
	mu       sync.Mutex
	presence map[string]any
}

func (w *Workspace) SetComposerState(sessionID string, open, hasDraft, navigating bool) {
	w.claims.mu.Lock()
	defer w.claims.mu.Unlock()
	w.claims.presence = map[string]any{
		"session_id": sessionID, "open": open, "has_draft": hasDraft, "navigating": navigating,
		"herdr_tab_id": os.Getenv("HERDR_TAB_ID"), "herdr_pane_id": os.Getenv("HERDR_PANE_ID"),
	}
	_ = w.read("client.presence", w.claims.presence, nil)
}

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
		if st.replaceHold(holds, sessionID, old[sessionID], got.HoldID) {
			continue
		}
		// The stream is blocked on this callback, so this release can't wait
		// for its cursor the way call does.
		if err := w.read("queue.release", map[string]any{"hold_id": got.HoldID}, nil); err != nil {
			slog.Warn("Failed to release an attached queue hold", "hold", got.HoldID, "error", err)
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

// HostRestarted is news that the host is back from a restart, in a new
// process or in place once it abandoned the restart, and takes the prompts
// it refused while it drained.
type HostRestarted struct{}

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
