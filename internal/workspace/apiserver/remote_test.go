package apiserver_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

// attach returns a remote workspace attached to h's server.
func attach(t *testing.T, h *harness) *remote.Workspace {
	t.Helper()
	w, err := remote.Attach(t.Context(), h.client("tui"), h.f.Config)
	require.NoError(t, err)
	return w
}

func TestAttachedChiefWindowReadsAndMarksLeads(t *testing.T) {
	h := start(t, false)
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
	require.Empty(t, w.NotCarried())
}

func TestAttachedAnswerAtAnEndpointWithoutTheChief(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)

	_, err := w.AnswerLeadQuestion(t.Context(), 1, "x")

	require.ErrorContains(t, err, "doesn't hold the lead's chief")
}
