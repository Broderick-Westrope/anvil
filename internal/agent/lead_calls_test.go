package agent

import (
	"fmt"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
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
	require.Equal(t, session.LeadClosedByUser, f.closedBy(t))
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

	got, err := f.c.MessageLead(t.Context(), f.leadID, "use main", MessageLeadOptions{})
	require.NoError(t, err)

	require.Equal(t, LeadMessageToChief, got.Delivered)
	require.NotEmpty(t, got.TurnID)
}

func TestMessageLeadRefusesAnUnknownLead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	_, err := f.c.MessageLead(t.Context(), "no-such-session", "x", MessageLeadOptions{})

	require.ErrorIs(t, err, ErrLeadNotFound)
}

func TestHandedBackSteersGoBackToTheClientThatSentThem(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease, err := c.leases.acquire("child", "root", "call", func(error) {})
	require.NoError(t, err)
	require.NoError(t, lease.steer("from the window", false, steerSender{}))
	require.NoError(t, lease.steer("from the gui", false, steerSender{client: "gui"}))

	c.handBackQueued("root", "child", lease.finalise(), nil)

	require.Len(t, c.TakeReturnedSteers("root"), 1, "the serving window takes only its own")
	pending := c.PendingReturnedSteers()
	require.Len(t, pending, 1)
	require.Equal(t, "gui", pending[0].Client)
	require.Equal(t, []string{"from the gui"}, pending[0].Steers)
}

func TestAHandedBackFollowUpDoesntHideTheSteersAfterIt(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	steers := []queuedInjection{
		{inj: message.InjectionContent{Kind: message.InjectionKindFollowUp, Text: "keep going"}, client: "gui"},
		{inj: message.InjectionContent{Text: "from the gui"}, client: "gui"},
	}

	c.handBackQueued("root", "child", steers, nil)

	pending := c.PendingReturnedSteers()
	require.Len(t, pending, 1)
	require.Equal(t, []string{"from the gui"}, pending[0].Steers, "a follow-up isn't a steer to hand back")
}

func TestMessageLeadForwardsWhenTheLeadIsFinishing(t *testing.T) {
	t.Parallel()
	f := newQuestionFixtureWithFinishingLease(t)

	got, err := f.c.MessageLead(t.Context(), f.leadID, "use main", MessageLeadOptions{})
	require.NoError(t, err)

	require.Equal(t, LeadMessageToChief, got.Delivered, "a lead building its result can't read a steer")
}

func newQuestionFixtureWithFinishingLease(t *testing.T) *leadQuestionFixture {
	t.Helper()
	f := newLeadQuestionFixture(t)
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "finishing", func(error) {})
	require.NoError(t, err)
	t.Cleanup(func() { f.c.leases.release(lease) })
	lease.finalise()
	return f
}

func TestOnlyASteersSenderTakesItBack(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease, err := c.leases.acquire("child", "root", "call", func(error) {})
	require.NoError(t, err)
	require.NoError(t, c.SteerSubagentFrom("child", "from the gui", false, "gui"))
	id := lease.queued()[0].ID

	_, err = c.TakeBackSubagentSteer("child", id)
	require.ErrorIs(t, err, ErrSteerReadOnly, "the serving window can't take the gui's steer")
	require.ErrorIs(t, c.RemoveSubagentSteerFrom("child", id, "other"), ErrSteerReadOnly)
	text, err := c.TakeBackSubagentSteerFrom("child", id, "gui")
	require.NoError(t, err)
	require.Equal(t, "from the gui", text)
}

func TestAnUnreadLeadMessageGoesToTheChief(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease, err := c.leases.acquire("lead", "chief", "call", func(error) {})
	require.NoError(t, err)
	require.NoError(t, c.steerLead("lead", "use main", MessageLeadOptions{}))

	unread := lease.finalise()

	require.Len(t, unread, 1)
	require.True(t, unread[0].toChief)
}
