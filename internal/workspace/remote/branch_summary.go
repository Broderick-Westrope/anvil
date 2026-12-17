package remote

import (
	"context"
	"log/slog"

	"github.com/Broderick-Westrope/anvil/internal/agent"
)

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
	if err := w.read("branch_summary.agents", nil, &agents); err != nil {
		slog.Warn("Failed to list the attached branch summarizers", "error", err)
		return nil
	}
	return agents
}

func (w *Workspace) AgentBranchWorthSummarizing(ctx context.Context, fromLeaf, target string) (bool, error) {
	var got struct {
		Worth bool `json:"worth"`
	}
	params := map[string]any{"from_leaf_id": fromLeaf, "target_id": target}
	if _, err := w.c.Call(ctx, "branch_summary.worth", params, &got); err != nil {
		return false, err
	}
	return got.Worth, nil
}
