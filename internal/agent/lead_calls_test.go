package agent

import (
	"fmt"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestCloseLeadClosesAStoppedLeadWithoutAToolCall(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	callID, err := f.c.CloseLead(t.Context(), f.leadID)
	require.NoError(t, err)

	notice := queuedResult(t, f.store, f.chief.ID)
	require.Equal(t, callID, notice.CallID)
	require.Contains(t, notice.Text, fmt.Sprintf("Lead %s is closed.", f.handle))
	require.NotZero(t, f.lead(t).ClosedAt)
	require.Contains(t, f.leadModel.lastPrompt(), config.DefaultChiefClosePrompt)
}

func TestCloseLeadRefusals(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		setup func(t *testing.T, f *leadQuestionFixture) string
		want  error
	}{
		"an unknown lead": {
			setup: func(*testing.T, *leadQuestionFixture) string { return "no-such-session" },
			want:  ErrLeadNotFound,
		},
		"a closed lead": {
			setup: func(t *testing.T, f *leadQuestionFixture) string {
				f.closeLead(t)
				queuedResult(t, f.store, f.chief.ID)
				return f.leadID
			},
			want: ErrLeadClosed,
		},
		"a lead with an open question": {
			setup: func(t *testing.T, f *leadQuestionFixture) string {
				f.ask(t, "Which branch?")
				return f.leadID
			},
			want: ErrLeadOpenQuestions,
		},
		"outside the chief's process": {
			setup: func(_ *testing.T, f *leadQuestionFixture) string {
				f.c.cfg.Overrides().ChiefSessionID = ""
				return f.leadID
			},
			want: session.ErrChiefReadOnly,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			id := tc.setup(t, f)

			_, err := f.c.CloseLead(t.Context(), id)

			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestMessageLeadForwardsAStoppedLeadsMessageToTheChief(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	got, err := f.c.MessageLead(t.Context(), f.leadID, "use main", false)
	require.NoError(t, err)

	require.Equal(t, LeadMessageToChief, got.Delivered)
	require.NotEmpty(t, got.TurnID)
}

func TestMessageLeadRefusesAnUnknownLead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	_, err := f.c.MessageLead(t.Context(), "no-such-session", "x", false)

	require.ErrorIs(t, err, ErrLeadNotFound)
}
