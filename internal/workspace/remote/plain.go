package remote

import (
	"context"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// -- Sessions --

// SaveSession saves only the title, as custom: its one caller saves an
// edited title.
func (w *Workspace) SaveSession(ctx context.Context, sess session.Session) (session.Session, error) {
	var saved api.Session
	if err := w.call(ctx, "session.rename", map[string]any{"id": sess.ID, "title": sess.Title, "custom": true}, &saved); err != nil {
		return session.Session{}, err
	}
	return apiconv.FromSession(saved), nil
}

func (w *Workspace) RenameSession(ctx context.Context, sessionID, title string, titleIsCustom bool) error {
	return w.call(ctx, "session.rename", map[string]any{"id": sessionID, "title": title, "custom": titleIsCustom}, nil)
}

func (w *Workspace) SetSessionPin(ctx context.Context, sessionID string, pinned bool, note string) error {
	return w.call(ctx, "session.pin", map[string]any{"id": sessionID, "pinned": pinned, "note": note}, nil)
}

func (w *Workspace) DeleteSession(ctx context.Context, sessionID string) error {
	return w.call(ctx, "session.delete", map[string]any{"id": sessionID}, nil)
}
