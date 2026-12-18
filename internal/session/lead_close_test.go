package session_test

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestChiefLeadsNameTheLeadAndItsLastCall(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	svc := f.store
	require.NoError(t, svc.CreateSubagentCall(ctx, session.SubagentCall{
		ID: "msg-2$$call-2", SessionID: f.lead.ID, Kind: session.SubagentCallResume,
		Background: true, State: session.SubagentCallRunning, InstanceID: "i1",
	}))
	_, err := svc.EndBackgroundSubagentCall(ctx, "msg-2$$call-2", "i1", session.SubagentCallFailed, "boom")
	require.NoError(t, err)

	got, err := svc.ChiefLeads(ctx, f.chief.ID, false)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "fix-the-leak", got[0].Handle)
	require.Equal(t, "child", got[0].Title)
	require.Equal(t, "grill", got[0].Command)
	require.True(t, got[0].Interactive)
	require.Equal(t, "msg-2$$call-2", got[0].LastCallID)
	require.Equal(t, session.SubagentCallFailed, got[0].LastCallState)
	require.NotZero(t, got[0].FinishedAt)
}

func TestChiefLeadsLeaveOutClosedLeadsUnlessAsked(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	closeLead(t, f.conn, f.lead.ID, time.Unix(50, 0))

	open, err := f.store.ChiefLeads(ctx, f.chief.ID, false)
	require.NoError(t, err)
	require.Empty(t, open)
	all, err := f.store.ChiefLeads(ctx, f.chief.ID, true)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, int64(50_000), all[0].ClosedAt)
}

func TestOpenQuestionsLeaveOutResolvedOnes(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	open := f.ask(t, "Which branch?")
	proposed := f.ask(t, "Which PR?")
	dismissed := f.ask(t, "Lunch?")
	require.NoError(t, f.store.ProposeAnswer(ctx, proposed.ID, "this one", ""))
	f.dismiss(t, dismissed.ID)

	got, err := f.store.ListOpenQuestions(ctx, f.chief.ID)
	require.NoError(t, err)
	var ids []int64
	for _, q := range got {
		ids = append(ids, q.ID)
	}
	require.Equal(t, []int64{open.ID, proposed.ID}, ids)
}

// startCloseCall stores a running background call in the fixture's lead,
// created at the current second.
// startCloseCall starts the close call id and returns the lead's newest
// question as it starts.
func (f questionFixture) startCloseCall(t *testing.T, id string) int64 {
	t.Helper()
	last, err := f.store.LastQuestionID(t.Context(), f.lead.ID)
	require.NoError(t, err)
	require.NoError(t, f.store.CreateSubagentCall(t.Context(), session.SubagentCall{
		ID: id, SessionID: f.lead.ID, Kind: session.SubagentCallResume,
		Background: true, State: session.SubagentCallRunning, InstanceID: "i1",
	}))
	return last
}

func (f questionFixture) closedAt(t *testing.T) int64 {
	t.Helper()
	lead, _, err := f.store.GetLead(t.Context(), f.lead.ID)
	require.NoError(t, err)
	return lead.ClosedAt
}

func TestACompletedCloseCallClosesTheLead(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	last := f.startCloseCall(t, "c1")

	var gotBlocking []int64
	won, err := f.store.EndLeadCloseCall(t.Context(), "c1", "i1", session.SubagentCallCompleted, last, func(closed bool, blocking []int64) string {
		gotBlocking = blocking
		return "notice"
	}, time.Unix(500, 0))
	require.NoError(t, err)
	require.True(t, won)
	require.Empty(t, gotBlocking)
	require.Equal(t, int64(500_000), f.closedAt(t))
	call, err := f.store.GetSubagentCall(t.Context(), "c1")
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallCompleted, call.State)
	require.Equal(t, "notice", call.Result)
}

func TestACloseCallLeavesTheLeadOpen(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		state session.SubagentCallState
		ask   bool
	}{
		"failed":                     {state: session.SubagentCallFailed},
		"interrupted":                {state: session.SubagentCallInterrupted},
		"cancelled":                  {state: session.SubagentCallCancelled},
		"asked a question meanwhile": {state: session.SubagentCallCompleted, ask: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newQuestionFixture(t)
			last := f.startCloseCall(t, "c1")
			var want []int64
			if tt.ask {
				q, err := f.store.CreateQuestion(t.Context(), f.lead.ID, "Really?", time.Now())
				require.NoError(t, err)
				f.dismiss(t, q.ID)
				want = []int64{q.ID}
			}
			var gotBlocking []int64
			won, err := f.store.EndLeadCloseCall(t.Context(), "c1", "i1", tt.state, last, func(closed bool, blocking []int64) string {
				gotBlocking = blocking
				return "notice"
			}, time.Unix(500, 0))
			require.NoError(t, err)
			require.True(t, won)
			require.Equal(t, want, gotBlocking)
			require.Zero(t, f.closedAt(t))
		})
	}
}

func TestACloseCallIgnoresQuestionsResolvedBeforeItStarted(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	// Asked and settled in the same second the close starts, which the
	// call row's whole-second start can't tell apart.
	q, err := f.store.CreateQuestion(t.Context(), f.lead.ID, "Really?", time.Now())
	require.NoError(t, err)
	f.dismiss(t, q.ID)
	last := f.startCloseCall(t, "c1")

	_, err = f.store.EndLeadCloseCall(t.Context(), "c1", "i1", session.SubagentCallCompleted, last,
		func(bool, []int64) string { return "notice" }, time.Now())
	require.NoError(t, err)
	require.NotZero(t, f.closedAt(t))
}

func TestACloseCallAnotherProcessOwnsChangesNothing(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	last := f.startCloseCall(t, "c1")

	won, err := f.store.EndLeadCloseCall(t.Context(), "c1", "other", session.SubagentCallCompleted, last,
		func(bool, []int64) string { return "notice" }, time.Unix(500, 0))
	require.NoError(t, err)
	require.False(t, won)
	require.Zero(t, f.closedAt(t))
}
