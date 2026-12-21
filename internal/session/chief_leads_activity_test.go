package session_test

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestALeadsActivityIsItsWorksEndOrLatestQuestion(t *testing.T) {
	t.Parallel()
	ended := func(state session.SubagentCallState, finished int64) session.ChiefLead {
		return session.ChiefLead{LastCallState: state, FinishedAt: finished}
	}
	// A close is a call of its own, so closing moves the lead's latest
	// call to the call before and makes the close call, ending at, the
	// latest.
	closedBy := func(l session.ChiefLead, by session.LeadCloser, at int64) session.ChiefLead {
		l.PrevCallState, l.PrevCallFinishedAt = l.LastCallState, l.FinishedAt
		l.LastCallState, l.FinishedAt = session.SubagentCallCompleted, at
		l.ClosedBy, l.ClosedAt = by, at
		return l
	}
	asked := func(l session.ChiefLead, at int64) session.ChiefLead {
		l.LastQuestionAt = at
		return l
	}
	// FinishedAt holds subagent_calls' seconds, so a call that ended in
	// the second starting at 20_000 may have ended as late as 20_999.
	tests := map[string]struct {
		lead     session.ChiefLead
		viewed   int64
		activity int64
		unseen   bool
	}{
		"nothing happened":                     {lead: session.ChiefLead{CreatedAt: 5}, activity: 0, unseen: false},
		"finished, never viewed":               {lead: ended(session.SubagentCallCompleted, 20_000), activity: 20_000, unseen: true},
		"failed, never viewed":                 {lead: ended(session.SubagentCallFailed, 20_000), activity: 20_000, unseen: true},
		"finished, viewed within its second":   {lead: ended(session.SubagentCallCompleted, 20_000), viewed: 20_998, activity: 20_000, unseen: true},
		"finished, viewed at its second's end": {lead: ended(session.SubagentCallCompleted, 20_000), viewed: 20_999, activity: 20_000, unseen: false},
		"stopped by the user":                  {lead: ended(session.SubagentCallCancelled, 20_000), activity: 0, unseen: false},
		"asked, never viewed":                  {lead: asked(session.ChiefLead{}, 20_000), activity: 20_000, unseen: true},
		"asked, viewed just before":            {lead: asked(session.ChiefLead{}, 20_000), viewed: 19_999, activity: 20_000, unseen: true},
		"asked, viewed at its millisecond":     {lead: asked(session.ChiefLead{}, 20_000), viewed: 20_000, activity: 20_000, unseen: false},
		"asked after the user stopped it":      {lead: asked(ended(session.SubagentCallCancelled, 20_000), 25_000), viewed: 21_000, activity: 25_000, unseen: true},
		"asked after an end seen":              {lead: asked(ended(session.SubagentCallCompleted, 20_000), 25_000), viewed: 21_000, activity: 25_000, unseen: true},
		"ended after a question seen":          {lead: asked(ended(session.SubagentCallCompleted, 26_000), 25_000), viewed: 25_500, activity: 26_000, unseen: true},
		"closed by the chief, never viewed":    {lead: closedBy(ended(session.SubagentCallCompleted, 29_000), session.LeadClosedByChief, 30_000), activity: 29_000, unseen: true},
		"closed by the chief, viewed in time":  {lead: closedBy(ended(session.SubagentCallCompleted, 29_000), session.LeadClosedByChief, 30_000), viewed: 29_998, activity: 29_000, unseen: true},
		"closed by the chief after it's seen":  {lead: closedBy(ended(session.SubagentCallCompleted, 29_000), session.LeadClosedByChief, 30_000), viewed: 29_999, activity: 29_000, unseen: false},
		"closed by the chief, failed work":     {lead: closedBy(ended(session.SubagentCallFailed, 29_000), session.LeadClosedByChief, 30_000), activity: 29_000, unseen: true},
		"closed by the chief after a stop":     {lead: closedBy(ended(session.SubagentCallCancelled, 29_000), session.LeadClosedByChief, 30_000), activity: 0, unseen: false},
		"closed by the chief with no work":     {lead: closedBy(session.ChiefLead{}, session.LeadClosedByChief, 30_000), activity: 0, unseen: false},
		"closed by the chief after a question": {lead: asked(closedBy(ended(session.SubagentCallCompleted, 29_000), session.LeadClosedByChief, 30_000), 29_500), viewed: 29_999, activity: 29_500, unseen: false},
		"closed by the user":                   {lead: closedBy(ended(session.SubagentCallCompleted, 29_000), session.LeadClosedByUser, 30_000), activity: 0, unseen: false},
		"closed by the user after a question":  {lead: asked(closedBy(ended(session.SubagentCallCompleted, 29_000), session.LeadClosedByUser, 30_000), 25_000), activity: 25_000, unseen: true},
		"closed with no closer":                {lead: closedBy(session.ChiefLead{}, "", 30_000), activity: 0, unseen: false},
		"open, with an earlier call stopped":   {lead: session.ChiefLead{LastCallState: session.SubagentCallCompleted, FinishedAt: 20_000, PrevCallState: session.SubagentCallCancelled, PrevCallFinishedAt: 10_000}, activity: 20_000, unseen: true},
		"waiting on its own job":               {lead: session.ChiefLead{LastCallState: session.SubagentCallCompleted, FinishedAt: 20_000, WaitingOn: "job: e2e"}, activity: 0, unseen: false},
		"failed with its own job running":      {lead: session.ChiefLead{LastCallState: session.SubagentCallFailed, FinishedAt: 20_000, WaitingOn: "job: e2e"}, activity: 20_000, unseen: true},
		"asked while waiting on its own job":   {lead: asked(session.ChiefLead{LastCallState: session.SubagentCallCompleted, FinishedAt: 20_000, WaitingOn: "job: e2e"}, 21_000), activity: 21_000, unseen: true},
		"open, ignoring an earlier call":       {lead: session.ChiefLead{LastCallState: session.SubagentCallCompleted, FinishedAt: 20_000, PrevCallState: session.SubagentCallCompleted, PrevCallFinishedAt: 30_000}, viewed: 21_000, activity: 20_000, unseen: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lead := tt.lead
			lead.ViewedAt = tt.viewed
			require.Equal(t, tt.activity, lead.LastActivityAt())
			require.Equal(t, tt.unseen, lead.Unseen())
		})
	}
}

// onlyLead is the fixture's lead, closed or not.
func (f questionFixture) onlyLead(t *testing.T) session.ChiefLead {
	t.Helper()
	got, err := f.store.ChiefLeads(t.Context(), f.chief.ID, true)
	require.NoError(t, err)
	require.Len(t, got, 1)
	return got[0]
}

func (f questionFixture) view(t *testing.T, at int64) {
	t.Helper()
	require.NoError(t, f.store.MarkLeadViewed(t.Context(), f.lead.ID, time.UnixMilli(at)))
}

func (f questionFixture) endCall(t *testing.T, id string, state session.SubagentCallState) {
	t.Helper()
	require.NoError(t, f.store.CreateSubagentCall(t.Context(), session.SubagentCall{
		ID: id, SessionID: f.lead.ID, Kind: session.SubagentCallResume,
		Background: true, State: session.SubagentCallRunning, InstanceID: "i1",
	}))
	_, err := f.store.EndBackgroundSubagentCall(t.Context(), id, "i1", state, "result")
	require.NoError(t, err)
}

func TestAFinishedCallIsUnseenUntilViewedAfterItsSecond(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	f.endCall(t, "msg-2$$call-2", session.SubagentCallCompleted)

	lead := f.onlyLead(t)
	require.NotZero(t, lead.FinishedAt)
	require.Equal(t, lead.FinishedAt, lead.LastActivityAt())
	require.True(t, lead.Unseen())

	f.view(t, lead.FinishedAt+998)
	require.True(t, f.onlyLead(t).Unseen(), "within the second the call ended in")
	f.view(t, lead.FinishedAt+999)
	require.False(t, f.onlyLead(t).Unseen())
}

func TestACallTheUserStoppedIsNoActivity(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	f.endCall(t, "msg-2$$call-2", session.SubagentCallCancelled)

	lead := f.onlyLead(t)
	require.NotZero(t, lead.FinishedAt)
	require.Zero(t, lead.LastActivityAt())
	require.False(t, lead.Unseen())
}

func TestAQuestionAskedMidRunIsActivity(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	require.NoError(t, f.store.CreateSubagentCall(t.Context(), session.SubagentCall{
		ID: "msg-2$$call-2", SessionID: f.lead.ID, Kind: session.SubagentCallResume,
		Background: true, State: session.SubagentCallRunning, InstanceID: "i1",
	}))
	first := f.ask(t, "Which branch?")
	require.NoError(t, f.store.BeginAnswer(t.Context(), first.ID, "main", time.Unix(150, 0)))
	f.markAnswered(t, first.ID)
	_, err := f.store.CreateQuestion(t.Context(), f.lead.ID, "And the base?", time.UnixMilli(200_500))
	require.NoError(t, err)

	lead := f.onlyLead(t)
	require.Equal(t, session.SubagentCallRunning, lead.LastCallState, "asked mid-run")
	require.Equal(t, int64(200_500), lead.LastQuestionAt, "the latest question")
	require.Equal(t, int64(200_500), lead.LastActivityAt())
	require.True(t, lead.Unseen())

	f.view(t, 200_499)
	require.True(t, f.onlyLead(t).Unseen())
	f.view(t, 200_500)
	require.False(t, f.onlyLead(t).Unseen(), "a question's time is milliseconds")
}

func TestOnlyAQuestionThatReachedTheUserIsActivity(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		settle func(t *testing.T, f questionFixture, id int64)
		counts bool
	}{
		"open": {settle: func(*testing.T, questionFixture, int64) {}, counts: true},
		"proposed by chief": {settle: func(t *testing.T, f questionFixture, id int64) {
			require.NoError(t, f.store.ProposeAnswer(t.Context(), id, "main", ""))
		}, counts: true},
		"answered by a user": {settle: func(t *testing.T, f questionFixture, id int64) {
			require.NoError(t, f.store.BeginAnswer(t.Context(), id, "main", time.Unix(150, 0)))
		}, counts: true},
		"answered by chief": {settle: func(t *testing.T, f questionFixture, id int64) {
			require.NoError(t, f.store.BeginChiefAnswer(t.Context(), id, "main", "obvious", time.Unix(150, 0)))
		}, counts: false},
		"dismissed by chief": {settle: func(t *testing.T, f questionFixture, id int64) {
			require.NoError(t, f.store.BeginDismissal(t.Context(), id, "not needed", time.Unix(150, 0)))
		}, counts: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newQuestionFixture(t)
			q := f.ask(t, "Which branch?")
			tt.settle(t, f, q.ID)
			f.markAnswered(t, q.ID)

			lead := f.onlyLead(t)
			if !tt.counts {
				require.Zero(t, lead.LastQuestionAt)
				require.False(t, lead.Unseen())
				return
			}
			require.Equal(t, int64(100_000), lead.LastQuestionAt)
			require.True(t, lead.Unseen())
		})
	}
}

// chiefClose closes the fixture's lead by a chief's close call, at
// closedAt.
func (f questionFixture) chiefClose(t *testing.T, closedAt time.Time) {
	t.Helper()
	last := f.startCloseCall(t, "chief-msg$$close-call")
	_, err := f.store.EndLeadCloseCall(t.Context(), "chief-msg$$close-call", "i1", session.SubagentCallCompleted, last,
		func(bool, []int64) string { return "closed" }, closedAt)
	require.NoError(t, err)
}

func TestAChiefsCloseKeepsALeadSeenOnceItsWorkEnded(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	f.endCall(t, "msg-2$$call-2", session.SubagentCallCompleted)
	worked := f.onlyLead(t)
	f.view(t, worked.FinishedAt+999)
	f.chiefClose(t, time.Now().Add(time.Hour))

	lead := f.onlyLead(t)
	require.Equal(t, session.LeadClosedByChief, lead.ClosedBy)
	require.Equal(t, "chief-msg$$close-call", lead.LastCallID)
	require.Equal(t, session.SubagentCallCompleted, lead.PrevCallState)
	require.Equal(t, worked.FinishedAt, lead.PrevCallFinishedAt, "the work's end")
	require.Equal(t, worked.FinishedAt, lead.LastActivityAt())
	require.False(t, lead.Unseen())
}

func TestAChiefsCloseLeavesUnseenWorkUnseen(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	f.endCall(t, "msg-2$$call-2", session.SubagentCallCompleted)
	worked := f.onlyLead(t)
	closedAt := time.Now().Add(time.Hour)
	f.chiefClose(t, closedAt)

	lead := f.onlyLead(t)
	require.Equal(t, closedAt.UnixMilli(), lead.ClosedAt)
	require.Equal(t, worked.FinishedAt, lead.LastActivityAt(), "the work's end, not the close")
	require.True(t, lead.Unseen())

	f.view(t, worked.FinishedAt+998)
	require.True(t, f.onlyLead(t).Unseen(), "within the second the work ended in")
	f.view(t, worked.FinishedAt+999)
	require.False(t, f.onlyLead(t).Unseen())
}

func TestAChiefsCloseAfterTheUserStoppedTheLeadIsNoActivity(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	f.endCall(t, "msg-2$$call-2", session.SubagentCallCancelled)
	f.chiefClose(t, time.Now())

	lead := f.onlyLead(t)
	require.Equal(t, session.SubagentCallCancelled, lead.PrevCallState)
	require.NotZero(t, lead.PrevCallFinishedAt)
	require.Zero(t, lead.LastActivityAt())
	require.False(t, lead.Unseen())
}

func TestAUsersCloseIsNoActivity(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	callID := session.UserCloseMessagePrefix + "1$$close-1"
	last := f.startCloseCall(t, callID)
	_, err := f.store.EndLeadCloseCall(t.Context(), callID, "i1", session.SubagentCallCompleted, last,
		func(bool, []int64) string { return "closed" }, time.Now())
	require.NoError(t, err)

	lead := f.onlyLead(t)
	require.Equal(t, session.LeadClosedByUser, lead.ClosedBy)
	require.NotZero(t, lead.FinishedAt, "its close call ended")
	require.Zero(t, lead.LastActivityAt())
	require.False(t, lead.Unseen())
}

func TestAnOpenLeadHasNoCloser(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	f.endCall(t, session.UserCloseMessagePrefix+"1$$close-1", session.SubagentCallFailed)

	lead := f.onlyLead(t)
	require.Empty(t, lead.ClosedBy)
	require.True(t, lead.Unseen(), "a close that failed is the lead's doing")
}

func TestChiefLeadsClosedSinceLeavesOutLeadsClosedBefore(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	closed := newChild(t, f.store, f.chief.ID, "msg-3$$call-3")
	_, err := f.store.CreateLeadSubagent(ctx, session.Subagent{
		SessionID: closed.ID, ParentSessionID: f.chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: f.chief.ID}, session.SubagentCall{ID: closed.ID + "-start", SessionID: closed.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	closeLead(t, f.conn, closed.ID, time.UnixMilli(50_000))

	ids := func(since int64) []string {
		got, err := f.store.ChiefLeadsClosedSince(ctx, f.chief.ID, since)
		require.NoError(t, err)
		var out []string
		for _, l := range got {
			out = append(out, l.SessionID)
		}
		return out
	}
	require.Equal(t, []string{f.lead.ID, closed.ID}, ids(50_000), "closed at it")
	require.Equal(t, []string{f.lead.ID}, ids(50_001), "open leads always")
	require.Equal(t, []string{f.lead.ID, closed.ID}, ids(0))
}

func TestChiefLeadsInReadsOnlyTheNamedLeads(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	var closed []string
	for _, id := range []string{"msg-3$$call-3", "msg-4$$call-4"} {
		child := newChild(t, f.store, f.chief.ID, id)
		_, err := f.store.CreateLeadSubagent(ctx, session.Subagent{
			SessionID: child.ID, ParentSessionID: f.chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
		}, session.Lead{ChiefSessionID: f.chief.ID}, session.SubagentCall{ID: child.ID + "-start", SessionID: child.ID, Kind: session.SubagentCallNew})
		require.NoError(t, err)
		closeLead(t, f.conn, child.ID, time.UnixMilli(50_000))
		closed = append(closed, child.ID)
	}
	q := f.ask(t, "Which branch?")

	ids := func(sessionIDs ...string) []string {
		got, err := f.store.ChiefLeadsIn(ctx, f.chief.ID, sessionIDs)
		require.NoError(t, err)
		var out []string
		for _, l := range got {
			out = append(out, l.SessionID)
		}
		return out
	}
	require.Equal(t, []string{closed[1]}, ids(closed[1]), "a closed lead, alone")
	require.Equal(t, []string{closed[1], f.lead.ID}, ids(closed[1], f.lead.ID), "in the order asked")
	require.Empty(t, ids(), "nothing named reads nothing")
	require.Empty(t, ids(""), "an empty ID isn't every lead")
	require.Empty(t, ids("nobody"))

	got, err := f.store.ChiefLeadsIn(ctx, f.chief.ID, []string{f.lead.ID})
	require.NoError(t, err)
	require.Len(t, got[0].Questions, 1)
	require.Equal(t, q.ID, got[0].Questions[0].ID)
	other, err := f.store.ChiefLeadsIn(ctx, "another-chief", []string{f.lead.ID})
	require.NoError(t, err)
	require.Empty(t, other, "only the chief's own")
}
