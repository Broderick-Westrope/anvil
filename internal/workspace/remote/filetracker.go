package remote

import (
	"context"
	"log/slog"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

func (w *Workspace) FileTrackerRecordRead(ctx context.Context, sessionID, path string) {
	if err := w.call(ctx, "filetracker.record_read", map[string]any{"session_id": sessionID, "path": path}, nil); err != nil {
		slog.Warn("Failed to record an attached file read", "path", path, "error", err)
	}
}

func (w *Workspace) FileTrackerLastReadTime(ctx context.Context, sessionID, path string) time.Time {
	var got struct {
		ReadAt int64 `json:"read_at"`
	}
	if _, err := w.c.Call(ctx, "filetracker.last_read", map[string]any{"session_id": sessionID, "path": path}, &got); err != nil {
		slog.Warn("Failed to read an attached file read time", "path", path, "error", err)
		return time.Time{}
	}
	return apiconv.FromUnixMillis(got.ReadAt)
}

func (w *Workspace) FileTrackerListReadFiles(ctx context.Context, sessionID string) ([]string, error) {
	var paths []string
	if _, err := w.c.Call(ctx, "filetracker.list", map[string]any{"session_id": sessionID}, &paths); err != nil {
		return nil, err
	}
	return paths, nil
}
