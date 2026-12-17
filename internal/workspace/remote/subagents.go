package remote

import (
	"context"
	"log/slog"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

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
