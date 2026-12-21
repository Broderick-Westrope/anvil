package apiserver_test

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

func attach(t *testing.T, h *harness) *remote.Workspace {
	t.Helper()
	w, err := remote.Attach(t.Context(), h.client("tui"), h.f.Config)
	require.NoError(t, err)
	return w
}

func TestAttachedChiefWindowReadsAndMarksLeads(t *testing.T) {
	h := startChief(t)
	chiefID, leadID := chiefWithLead(t, h)
	w := attach(t, h)

	leads, err := w.ChiefLeads(t.Context(), chiefID)
	require.NoError(t, err)
	require.Len(t, leads, 1)
	require.Equal(t, leadID, leads[0].SessionID)
	require.Equal(t, session.LeadDone, leads[0].Display)
	require.False(t, leads[0].EndSeen())

	require.NoError(t, w.MarkLeadViewed(t.Context(), leadID))
	leads, err = w.ChiefLeads(t.Context(), chiefID)
	require.NoError(t, err)
	require.True(t, leads[0].EndSeen())
}

func TestAttachedAnswerAtAnEndpointWithoutTheChief(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)

	_, err := w.AnswerLeadQuestion(t.Context(), 1, "x")

	require.ErrorContains(t, err, "doesn't hold the lead's chief")
}

func TestAttachedChiefWindowReadsTheChiefsOpenAsks(t *testing.T) {
	h := startChief(t)
	chiefID, leadID := chiefWithLead(t, h)
	open, err := h.f.Sessions.CreateChiefAsk(h.f.Context, chiefID, "Point the PR at v0.1.1?", "", time.Unix(100, 0))
	require.NoError(t, err)
	proposed, err := h.f.Sessions.CreateChiefAsk(h.f.Context, chiefID, "Tag v0.1.1?", "Yes.", time.Unix(101, 0))
	require.NoError(t, err)
	later, err := h.f.Sessions.CreateChiefAsk(h.f.Context, chiefID, "Close the old branch?", "", time.Unix(102, 0))
	require.NoError(t, err)
	resolved, err := h.f.Sessions.CreateChiefAsk(h.f.Context, chiefID, "Nudge the reviewer?", "", time.Unix(103, 0))
	require.NoError(t, err)
	_, err = h.f.Sessions.ResolveChiefAsk(h.f.Context, resolved.ID, false, "done", time.Unix(104, 0))
	require.NoError(t, err)
	_, err = h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Unix(105, 0))
	require.NoError(t, err)

	got, err := attach(t, h).ChiefAsks(t.Context(), chiefID)

	require.NoError(t, err)
	ids := make([]int64, 0, len(got))
	for _, q := range got {
		require.True(t, q.IsChiefAsk())
		ids = append(ids, q.ID)
	}
	require.Equal(t, []int64{open.ID, proposed.ID, later.ID}, ids, "open and proposed asks, oldest first, and no lead's question")
	require.Equal(t, "Yes.", got[1].Proposal)
}
