package remote

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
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

// -- Messages --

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

// -- Queue holds --

// AgentEditQueued takes the prompt back to edit; the server holds the
// queue until AgentEndQueueEdit releases the edit's hold.
func (w *Workspace) AgentEditQueued(sessionID, itemID string) (agent.QueuedInput, error) {
	var got struct {
		Input  api.QueuedInput `json:"input"`
		HoldID string          `json:"hold_id"`
	}
	if err := w.call(context.Background(), "queue.edit", map[string]any{"session_id": sessionID, "item_id": itemID}, &got); err != nil {
		return agent.QueuedInput{}, err
	}
	st := w.plain()
	w.release(st.putHold(st.editHolds, sessionID, got.HoldID))
	return apiconv.FromQueuedInput(got.Input), nil
}

func (w *Workspace) AgentEndQueueEdit(sessionID string) {
	st := w.plain()
	w.release(st.takeHold(st.editHolds, sessionID))
}

func (w *Workspace) AgentSetQueueDialogOpen(sessionID string, open bool) {
	st := w.plain()
	if !open {
		w.release(st.takeHold(st.dialogHolds, sessionID))
		return
	}
	var got struct {
		HoldID string `json:"hold_id"`
	}
	if err := w.call(context.Background(), "queue.hold", map[string]any{"session_id": sessionID}, &got); err != nil {
		slog.Warn("Failed to hold the attached queue", "session", sessionID, "error", err)
		return
	}
	w.release(st.putHold(st.dialogHolds, sessionID, got.HoldID))
}

func (w *Workspace) release(holdID string) {
	if holdID == "" {
		return
	}
	if err := w.call(context.Background(), "queue.release", map[string]any{"hold_id": holdID}, nil); err != nil {
		slog.Warn("Failed to release an attached queue hold", "hold", holdID, "error", err)
	}
}

// -- Subagents --

func (w *Workspace) AgentSteerSubagent(childSessionID, text string, interrupt bool) error {
	return w.call(context.Background(), "subagent.steer", map[string]any{"child_session_id": childSessionID, "text": text, "interrupt": interrupt}, nil)
}

func (w *Workspace) AgentCancelSubagent(childSessionID string) bool {
	var got struct {
		Cancelled bool `json:"cancelled"`
	}
	if err := w.call(context.Background(), "subagent.cancel", map[string]any{"child_session_id": childSessionID}, &got); err != nil {
		slog.Warn("Failed to cancel an attached subagent", "session", childSessionID, "error", err)
		return false
	}
	return got.Cancelled
}

// GetSubagentCall fails with sql.ErrNoRows, as in process, when the server
// answers not_found.
func (w *Workspace) GetSubagentCall(ctx context.Context, callID string) (session.SubagentCall, error) {
	var got api.StoredSubagentCall
	if _, err := w.c.Call(ctx, "subagent_call.get", map[string]any{"id": callID}, &got); err != nil {
		return session.SubagentCall{}, err
	}
	return apiconv.FromStoredSubagentCall(got), nil
}

func (w *Workspace) AgentRemoveSubagentSteer(childSessionID, id string) error {
	return w.call(context.Background(), "subagent.steer_remove", map[string]any{"child_session_id": childSessionID, "id": id}, nil)
}

func (w *Workspace) AgentTakeBackSubagentSteer(childSessionID, id string) (string, error) {
	var got struct {
		Text string `json:"text"`
	}
	if err := w.call(context.Background(), "subagent.steer_take_back", map[string]any{"child_session_id": childSessionID, "id": id}, &got); err != nil {
		return "", err
	}
	return got.Text, nil
}

func (w *Workspace) AgentRegenerateTitle(ctx context.Context, sessionID string) error {
	return w.call(ctx, "session.regenerate_title", map[string]any{"id": sessionID}, nil)
}

func (w *Workspace) AgentSummarize(ctx context.Context, sessionID string) error {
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

// -- Branch summaries --

func (w *Workspace) AgentStartBranchSummary(req agent.BranchSummaryRequest) (string, error) {
	var got struct {
		RunID string `json:"run_id"`
	}
	params := map[string]any{
		"session_id": req.SessionID, "from_leaf_id": req.FromLeafID, "target_id": req.TargetID,
		"agent": req.Agent, "focus": req.Focus, "child_session_id": req.ChildSessionID,
	}
	if err := w.call(context.Background(), "branch_summary.start", params, &got); err != nil {
		return "", err
	}
	return got.RunID, nil
}

func (w *Workspace) AgentCancelBranchSummary(sessionID string) {
	if err := w.call(context.Background(), "branch_summary.cancel", map[string]any{"session_id": sessionID}, nil); err != nil {
		slog.Warn("Failed to cancel an attached branch summary", "session", sessionID, "error", err)
	}
}

func (w *Workspace) AgentDiscardBranchSummary(ctx context.Context, sessionID, summaryID string) error {
	return w.call(ctx, "branch_summary.discard", map[string]any{"session_id": sessionID, "summary_id": summaryID}, nil)
}

func (w *Workspace) AgentBranchSummarizers() []string {
	var agents []string
	if _, err := w.c.Call(context.Background(), "branch_summary.agents", nil, &agents); err != nil {
		slog.Warn("Failed to list the attached branch summarizers", "error", err)
		return nil
	}
	return agents
}

func (w *Workspace) AgentBranchWorthSummarizing(ctx context.Context, fromLeaf, target string) (bool, error) {
	w.mu.Lock()
	sessionID := w.transcript.Messages[fromLeaf].SessionID
	w.mu.Unlock()
	var got struct {
		Worth bool `json:"worth"`
	}
	params := map[string]any{"session_id": sessionID, "from_leaf_id": fromLeaf, "target_id": target}
	if _, err := w.c.Call(ctx, "branch_summary.worth", params, &got); err != nil {
		return false, err
	}
	return got.Worth, nil
}

// -- Model, permissions, file tracker, LSP, project --

// GetDefaultSmallModel returns the zero model when the call fails, as the
// signature leaves no room for an error.
func (w *Workspace) GetDefaultSmallModel(providerID string) config.SelectedModel {
	var got config.SelectedModel
	if _, err := w.c.Call(context.Background(), "model.default_small", map[string]any{"provider": providerID}, &got); err != nil {
		slog.Warn("Failed to read the attached default small model", "provider", providerID, "error", err)
	}
	return got
}

func (w *Workspace) PermissionUnresolvedCount(ctx context.Context, since time.Time) (int, error) {
	var got struct {
		Count int `json:"count"`
	}
	if _, err := w.c.Call(ctx, "permission.unresolved_count", map[string]any{"since": apiconv.UnixMillis(since)}, &got); err != nil {
		return 0, err
	}
	return got.Count, nil
}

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

func (w *Workspace) LSPStart(ctx context.Context, path string) {
	if err := w.call(ctx, "lsp.start", map[string]any{"path": path}, nil); err != nil {
		slog.Warn("Failed to start the attached LSP", "path", path, "error", err)
	}
}

// LSPStopAll does nothing: stopping the server's LSP clients would disturb
// its other clients, and idle reaping stops them anyway.
func (w *Workspace) LSPStopAll(context.Context) {}

func (w *Workspace) InitializePrompt() (string, error) {
	var got struct {
		Prompt string `json:"prompt"`
	}
	if _, err := w.c.Call(context.Background(), "project.init_prompt", nil, &got); err != nil {
		return "", err
	}
	return got.Prompt, nil
}
