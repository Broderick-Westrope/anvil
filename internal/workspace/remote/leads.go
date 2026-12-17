package remote

import (
	"context"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

func (w *Workspace) ChiefLeads(ctx context.Context, chiefSessionID string) ([]workspace.ChiefLead, error) {
	var leads []api.Lead
	if _, err := w.c.Call(ctx, "lead.list", map[string]any{"chief_session_id": chiefSessionID}, &leads); err != nil {
		return nil, err
	}
	out := make([]workspace.ChiefLead, 0, len(leads))
	for _, l := range leads {
		out = append(out, apiconv.FromLead(l))
	}
	return out, nil
}

func (w *Workspace) MarkLeadViewed(ctx context.Context, sessionID string) error {
	return w.call(ctx, "lead.mark_viewed", map[string]any{"session_id": sessionID}, nil)
}

func (w *Workspace) AnswerLeadQuestion(ctx context.Context, id int64, text string) (int64, error) {
	var got struct {
		AnswerSentAt int64 `json:"answer_sent_at"`
	}
	if err := w.call(ctx, "question.answer", map[string]any{"id": id, "text": text}, &got); err != nil {
		return 0, err
	}
	return got.AnswerSentAt, nil
}
