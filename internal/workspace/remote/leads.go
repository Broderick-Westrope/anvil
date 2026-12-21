package remote

import (
	"cmp"
	"context"
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

func (w *Workspace) ChiefLeads(ctx context.Context, chiefSessionID string) ([]workspace.ChiefLead, error) {
	var leads []api.Lead
	if _, err := w.c.Call(ctx, "lead.list", map[string]any{"chief_session_id": chiefSessionID}, &leads); err != nil {
		return nil, err
	}
	var out []workspace.ChiefLead
	for _, l := range leads {
		out = append(out, apiconv.FromLead(l))
	}
	return out, nil
}

func (w *Workspace) ChiefAsks(ctx context.Context, chiefSessionID string) ([]session.LeadQuestion, error) {
	var asks []session.LeadQuestion
	for _, state := range []session.QuestionState{session.QuestionOpen, session.QuestionProposed} {
		var qs []api.Question
		params := map[string]any{"chief_session_id": chiefSessionID, "state": state, "limit": session.MaxQuestionListLimit}
		if _, err := w.c.Call(ctx, "question.list", params, &qs); err != nil {
			return nil, err
		}
		for _, q := range qs {
			if ask := apiconv.FromQuestion(q); ask.IsChiefAsk() {
				asks = append(asks, ask)
			}
		}
	}
	slices.SortFunc(asks, func(a, b session.LeadQuestion) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return asks, nil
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
