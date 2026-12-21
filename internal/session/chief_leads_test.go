package session_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestChiefLeadsListsEachOpenLeadWithItsStateAndQuestions(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	svc := f.store

	require.NoError(t, svc.CreateSubagentCall(ctx, session.SubagentCall{
		ID: "msg-1$$call-1", SessionID: f.lead.ID, Kind: session.SubagentCallNew,
		Background: true, State: session.SubagentCallRunning, InstanceID: "me",
	}))
	_, err := svc.EndBackgroundSubagentCall(ctx, "msg-1$$call-1", "me", session.SubagentCallCompleted, "done")
	require.NoError(t, err)
	require.NoError(t, svc.CreateSubagentCall(ctx, session.SubagentCall{
		ID: "msg-2$$call-2", SessionID: f.lead.ID, Kind: session.SubagentCallResume,
		Background: true, State: session.SubagentCallRunning, InstanceID: "me",
	}))
	require.NoError(t, svc.AddCost(ctx, f.lead.ID, 1.5))
	require.NoError(t, svc.MarkLeadViewed(ctx, f.lead.ID, time.Unix(300, 0)))
	open := f.ask(t, "Which branch?")
	proposed := f.ask(t, "Push?")
	require.NoError(t, f.store.ProposeAnswer(ctx, proposed.ID, "no", ""))
	answered := f.ask(t, "Name?")
	require.NoError(t, f.store.BeginAnswer(ctx, answered.ID, "x", time.Unix(350, 0)))
	f.markAnswered(t, answered.ID)
	_, err = f.store.HoldQuestionWakes(ctx, []int64{open.ID}, time.Unix(360, 0), session.WakeHeldBudget)
	require.NoError(t, err)

	closed := newChild(t, svc, f.chief.ID, "msg-3$$call-3")
	_, err = svc.CreateLeadSubagent(ctx, session.Subagent{
		SessionID: closed.ID, ParentSessionID: f.chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: f.chief.ID}, session.SubagentCall{ID: closed.ID + "-start", SessionID: closed.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	closeLead(t, f.conn, closed.ID, time.Unix(400, 0))

	got, err := svc.ChiefLeads(ctx, f.chief.ID, false)

	require.NoError(t, err)
	require.Len(t, got, 1, "closed leads are left out")
	lead := got[0]
	require.Equal(t, f.lead.ID, lead.SessionID)
	require.Equal(t, "fix-the-leak", lead.Handle)
	require.Equal(t, f.lead.Title, lead.Title)
	require.Equal(t, "grill", lead.Command)
	require.True(t, lead.Interactive)
	require.Equal(t, "msg-2$$call-2", lead.LastCallID, "the latest call")
	require.Equal(t, session.SubagentCallRunning, lead.LastCallState)
	require.Empty(t, lead.LastCallResult, "a running call's result isn't read")
	require.True(t, lead.Running)
	require.Greater(t, lead.LastCallStartedAt, time.Now().Add(-time.Minute).UnixMilli(), "Unix milliseconds")
	require.Zero(t, lead.FinishedAt)
	require.Equal(t, lead.LastCallStartedAt, stateSince(lead))
	require.Equal(t, int64(300_000), lead.ViewedAt)
	require.InDelta(t, 1.5, lead.Cost, 1e-9)
	require.Len(t, lead.Questions, 2, "open and proposed only")
	require.Equal(t, open.ID, lead.Questions[0].ID)
	require.Equal(t, int64(360_000), lead.Questions[0].WakeHeldAt)
	require.Equal(t, session.QuestionProposed, lead.Questions[1].State)
}

func TestChiefLeadsLabelsALeadWithItsTitleWhenItHasNoLabel(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	labelled := newChild(t, f.store, f.chief.ID, "msg-2$$call-2")
	_, err := f.store.CreateLeadSubagent(ctx, session.Subagent{
		SessionID: labelled.ID, ParentSessionID: f.chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: f.chief.ID, Label: "Fix the parser leak"}, session.SubagentCall{ID: labelled.ID + "-start", SessionID: labelled.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)

	got, err := f.store.ChiefLeads(ctx, f.chief.ID, false)

	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, f.lead.Title, got[0].Label, "a lead from before labels")
	require.Equal(t, "Fix the parser leak", got[1].Label)
	require.Equal(t, labelled.Title, got[1].Title)
}

func TestChiefLeadsShowsAFinishedLeadSinceItsEnd(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	svc := f.store
	require.NoError(t, svc.CreateSubagentCall(ctx, session.SubagentCall{
		ID: "msg-1$$call-1", SessionID: f.lead.ID, Kind: session.SubagentCallNew,
		Background: true, State: session.SubagentCallRunning, InstanceID: "me",
	}))
	_, err := svc.EndBackgroundSubagentCall(ctx, "msg-1$$call-1", "me", session.SubagentCallFailed, "boom")
	require.NoError(t, err)
	inFlight := f.ask(t, "Which branch?")
	require.NoError(t, f.store.BeginAnswer(ctx, inFlight.ID, "main", time.Unix(350, 0)))

	got, err := f.store.ChiefLeads(ctx, f.chief.ID, false)

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, session.SubagentCallFailed, got[0].LastCallState)
	require.Equal(t, "boom", got[0].LastCallResult)
	require.False(t, got[0].Running)
	require.Greater(t, got[0].FinishedAt, time.Now().Add(-time.Minute).UnixMilli(), "Unix milliseconds")
	require.Equal(t, got[0].FinishedAt, stateSince(got[0]))
	require.Equal(t, int64(350_000), got[0].Questions[0].AnswerSentAt, "the answer in flight shows")
}

func TestChiefLeadsOfALeadOnItsFirstCall(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)

	got, err := f.store.ChiefLeads(t.Context(), f.chief.ID, false)

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, f.lead.ID+"-start", got[0].LastCallID, "stored with the lead")
	require.Empty(t, got[0].Questions)
	require.NotZero(t, got[0].CreatedAt)
	require.Equal(t, got[0].LastCallStartedAt, stateSince(got[0]))
}

// stateSince is when lead entered its state, with no call running here.
func stateSince(lead session.ChiefLead) int64 {
	_, since := lead.State(false, func(string, int, int64) bool { return false })
	return since
}

func TestLeadState(t *testing.T) {
	t.Parallel()
	last := func(state session.SubagentCallState) session.ChiefLead {
		return session.ChiefLead{
			LastCallState: state, Running: state == session.SubagentCallRunning,
			LastCallStartedAt: 10_000, FinishedAt: 20_000, LastCallInstanceID: "other",
		}
	}
	closed := func(lead session.ChiefLead) session.ChiefLead {
		lead.ClosedAt = 30
		return lead
	}
	unfinished := last(session.SubagentCallRunning)
	unfinished.FinishedAt = 0
	waiting := func(lead session.ChiefLead) session.ChiefLead {
		lead.WaitingOn = "job: gh pr checks --watch"
		return lead
	}
	tests := map[string]struct {
		lead           session.ChiefLead
		runningHere    bool
		ownedElsewhere bool
		want           session.LeadState
		since          int64
	}{
		"no call yet":                          {lead: session.ChiefLead{CreatedAt: 5}, want: session.LeadIdle, since: 5},
		"running here":                         {lead: unfinished, runningHere: true, want: session.LeadWorking, since: 10_000},
		"running here, no row":                 {lead: session.ChiefLead{CreatedAt: 5}, runningHere: true, want: session.LeadWorking},
		"running elsewhere":                    {lead: unfinished, ownedElsewhere: true, want: session.LeadWorking, since: 10_000},
		"its owner died":                       {lead: unfinished, want: session.LeadInterrupted, since: 10_000},
		"completed":                            {lead: last(session.SubagentCallCompleted), want: session.LeadDone, since: 20_000},
		"failed":                               {lead: last(session.SubagentCallFailed), want: session.LeadError, since: 20_000},
		"interrupted":                          {lead: last(session.SubagentCallInterrupted), want: session.LeadInterrupted, since: 20_000},
		"cancelled":                            {lead: last(session.SubagentCallCancelled), want: session.LeadIdle, since: 20_000},
		"closed":                               {lead: closed(last(session.SubagentCallCompleted)), want: session.LeadClosed, since: 30},
		"closed but running":                   {lead: closed(unfinished), runningHere: true, want: session.LeadWorking, since: 10_000},
		"completed with its own job running":   {lead: waiting(last(session.SubagentCallCompleted)), want: session.LeadWaiting, since: 20_000},
		"woken by its job":                     {lead: waiting(unfinished), runningHere: true, want: session.LeadWorking, since: 10_000},
		"failed with its own job running":      {lead: waiting(last(session.SubagentCallFailed)), want: session.LeadError, since: 20_000},
		"stopped with its own job running":     {lead: waiting(last(session.SubagentCallCancelled)), want: session.LeadIdle, since: 20_000},
		"closed with its own job still ending": {lead: waiting(closed(last(session.SubagentCallCompleted))), want: session.LeadClosed, since: 30},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			elsewhere := func(instanceID string, _ int, _ int64) bool {
				return tt.ownedElsewhere && instanceID == "other"
			}
			state, since := tt.lead.State(tt.runningHere, elsewhere)
			require.Equal(t, tt.want, state)
			require.Equal(t, tt.since, since)
		})
	}
}

func TestALeadsEndIsSeenOnlyWhenViewedAfterItsSecond(t *testing.T) {
	t.Parallel()
	// FinishedAt holds subagent_calls' seconds, so the call ended at some
	// time in the second starting at 20_000.
	tests := map[string]struct {
		finished, viewed int64
		want             bool
	}{
		"no call has ended":          {viewed: 0, want: true},
		"never viewed":               {finished: 20_000, want: false},
		"viewed before its second":   {finished: 20_000, viewed: 19_999, want: false},
		"viewed within its second":   {finished: 20_000, viewed: 20_500, want: false},
		"viewed at its second's end": {finished: 20_000, viewed: 20_999, want: true},
		"viewed after its second":    {finished: 20_000, viewed: 21_000, want: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lead := session.ChiefLead{FinishedAt: tt.finished, ViewedAt: tt.viewed}
			require.Equal(t, tt.want, lead.EndSeen())
		})
	}
}

func TestChiefLeadsReadsOnlyAFinishedOrFailedCallsResultCapped(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		state  session.SubagentCallState
		result string
		want   int
	}{
		"completed, capped": {state: session.SubagentCallCompleted, result: strings.Repeat("r", 20_000), want: 16_384},
		"failed":            {state: session.SubagentCallFailed, result: "boom", want: 4},
		"interrupted":       {state: session.SubagentCallInterrupted, result: "resume it", want: 0},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newQuestionFixture(t)
			ctx := t.Context()
			require.NoError(t, f.store.CreateSubagentCall(ctx, session.SubagentCall{
				ID: "msg-1$$call-1", SessionID: f.lead.ID, Kind: session.SubagentCallNew,
				Background: true, State: session.SubagentCallRunning, InstanceID: "me",
			}))
			_, err := f.store.EndBackgroundSubagentCall(ctx, "msg-1$$call-1", "me", tc.state, tc.result)
			require.NoError(t, err)

			got, err := f.store.ChiefLeads(ctx, f.chief.ID, false)

			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Len(t, got[0].LastCallResult, tc.want)
		})
	}
}
