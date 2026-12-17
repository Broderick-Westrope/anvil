package remote

import (
	"context"
	"log/slog"
)

func (w *Workspace) LSPStart(ctx context.Context, path string) {
	if err := w.call(ctx, "lsp.start", map[string]any{"path": path}, nil); err != nil {
		slog.Warn("Failed to start the attached LSP", "path", path, "error", err)
	}
}

// LSPStopAll does nothing: stopping the server's LSP clients would disturb
// its other clients, and idle reaping stops them anyway.
func (w *Workspace) LSPStopAll(context.Context) {}
