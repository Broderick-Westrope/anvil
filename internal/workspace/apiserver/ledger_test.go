package apiserver_test

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

func TestLeadsCarryTheirLabel(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE leads SET label = ? WHERE session_id = ?", "fix the leak", leadID)
	require.NoError(t, err)

	var leads []api.Lead
	_, err = h.client("gui").Call(t.Context(), "lead.list", nil, &leads)
	require.NoError(t, err)
	require.Equal(t, "fix the leak", leads[0].Label)
}

func TestQuestionListIsTheChiefsLedger(t *testing.T) {
	h := startChief(t)
	chiefID, leadID := chiefWithLead(t, h)
	q, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Now())
	require.NoError(t, err)
	require.NoError(t, h.f.Sessions.BeginChiefAnswer(h.f.Context, q.ID, "main", "the repo uses main", time.Now()))

	var got []api.Question
	_, err = h.client("gui").Call(t.Context(), "question.list", map[string]any{"chief_verdict": "answered", "limit": 10}, &got)
	require.NoError(t, err)

	require.Len(t, got, 1)
	require.Equal(t, chiefID, got[0].ChiefID)
	require.NotNil(t, got[0].Chief)
	require.Equal(t, "answered", got[0].Chief.Verdict)
	require.Equal(t, "the repo uses main", got[0].Chief.Reason)

	_, err = start(t, false).client("gui").Call(t.Context(), "question.list", map[string]any{"limit": 10}, &got)
	require.NoError(t, err, "an endpoint without a chief reads the shared ledger too")
}

func TestUsageSummary(t *testing.T) {
	h := startChief(t)
	chiefID, _ := chiefWithLead(t, h)
	now := time.Now().UnixMilli()

	var got api.UsageSummary
	_, err := h.client("gui").Call(t.Context(), "usage.summary", map[string]any{"from": now - 3600_000, "to": now + 1000, "chief_session_id": chiefID}, &got)
	require.NoError(t, err)
	require.Equal(t, now-3600_000, got.From)

	_, err = h.client("gui").Call(t.Context(), "usage.summary", map[string]any{"from": now, "to": now}, nil)
	requireReason(t, err, api.ReasonBadRequest)
}
