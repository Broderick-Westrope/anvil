package remote

import (
	"context"
	"errors"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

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

func (w *Workspace) messages(ctx context.Context, method string, params map[string]any) ([]message.Message, error) {
	var wire []api.Message
	if _, err := w.c.Call(ctx, method, params, &wire); err != nil {
		return nil, err
	}
	return apiconv.FromMessages(wire)
}

func (w *Workspace) ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return w.messages(ctx, "message.list_user", map[string]any{"session_id": sessionID})
}

func (w *Workspace) ListUserMessagesByWorkingDir(ctx context.Context, workingDir string) ([]message.Message, error) {
	return w.messages(ctx, "message.list_user", map[string]any{"working_dir": workingDir})
}

func (w *Workspace) GetAllSessionMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return w.messages(ctx, "message.tree", map[string]any{"session_id": sessionID})
}

// GetBranchPath seeds the store like ListMessages, since the TUI opens a
// session from its branch path and later appends must find the messages.
func (w *Workspace) GetBranchPath(ctx context.Context, leafMessageID string) ([]message.Message, error) {
	w.mu.Lock()
	sessionID := w.transcript.Messages[leafMessageID].SessionID
	w.mu.Unlock()
	var wire api.Messages
	params := map[string]any{"session_id": sessionID, "leaf_id": leafMessageID}
	if _, err := w.c.Call(ctx, "message.branch_path", params, &wire); err != nil {
		return nil, err
	}
	msgs, err := apiconv.FromMessages(wire.Messages)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	for _, m := range msgs {
		if _, ok := w.transcript.Messages[m.ID]; !ok {
			w.transcript.Messages[m.ID] = m
			w.transcript.Order = append(w.transcript.Order, m.ID)
		}
	}
	w.mu.Unlock()
	return msgs, nil
}

func (w *Workspace) MoveLeaf(ctx context.Context, sessionID, leafMessageID string) error {
	return w.call(ctx, "session.move_leaf", map[string]any{"session_id": sessionID, "leaf_id": leafMessageID}, nil)
}

func (w *Workspace) WriteMetadataEntry(ctx context.Context, sessionID string, params message.CreateMessageParams) error {
	if params.ParentMessageID != "" {
		return errors.New("metadata entries go on the session's current leaf; leave ParentMessageID empty")
	}
	entry, err := apiconv.MetadataEntry(sessionID, params)
	if err != nil {
		return err
	}
	return w.call(ctx, "message.write_metadata", entry, nil)
}

func (w *Workspace) AgentRegenerateTitle(ctx context.Context, sessionID string) error {
	ctx, cancel := withDefaultDeadline(ctx, w.deadlines.agent)
	defer cancel()
	return w.call(ctx, "session.regenerate_title", map[string]any{"id": sessionID}, nil)
}

func (w *Workspace) AgentSummarize(ctx context.Context, sessionID string) error {
	ctx, cancel := withDefaultDeadline(ctx, w.deadlines.agent)
	defer cancel()
	return w.call(ctx, "session.compact", map[string]any{"id": sessionID}, nil)
}

func (w *Workspace) AgentCarryResults(ctx context.Context, sessionID string) (string, error) {
	var got struct {
		LeafID string `json:"leaf_id"`
	}
	if err := w.call(ctx, "session.carry_results", map[string]any{"id": sessionID}, &got); err != nil {
		return "", err
	}
	return got.LeafID, nil
}
