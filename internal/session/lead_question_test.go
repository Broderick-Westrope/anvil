package session_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// questionFixture is a chief with one lead, "fix-the-leak", started on an
// interactive command.
type questionFixture struct {
	store session.Service
	conn  *sql.DB
	chief session.Session
	lead  session.Session
}

func newQuestionFixture(t *testing.T) questionFixture {
	t.Helper()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Release(dataDir) })
	svc := session.NewService(db.New(conn), conn)
	ctx := t.Context()

	chief, err := svc.Create(ctx, "chief", "/tmp")
	require.NoError(t, err)
	lead := newChild(t, svc, chief.ID, "msg-1$$call-1")
	_, err = svc.CreateLeadSubagent(ctx, session.Subagent{
		SessionID: lead.ID, ParentSessionID: chief.ID, Handle: "fix-the-leak", Origin: session.SubagentOriginTask,
		AgentType: "lead", Depth: 3, Provider: "p", Model: "m",
	}, session.Lead{ChiefSessionID: chief.ID, Command: "grill", Interactive: true}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	return questionFixture{store: svc, conn: conn, chief: chief, lead: lead}
}

func (f questionFixture) ask(t *testing.T, body string) session.LeadQuestion {
	t.Helper()
	q, err := f.store.CreateQuestion(t.Context(), f.lead.ID, body, time.Unix(100, 0))
	require.NoError(t, err)
	return q
}

// claim claims the notices of ids in a transaction of its own.
func (f questionFixture) claim(t *testing.T, ids ...int64) []int64 {
	t.Helper()
	tx, err := f.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	won, err := f.store.ClaimQuestionNotices(t.Context(), tx, ids, time.Unix(200, 0))
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return won
}

// closeLead marks the lead in sessionID closed at at, as a lead_close call
// that completed would.
func closeLead(t *testing.T, conn *sql.DB, sessionID string, at time.Time) {
	t.Helper()
	_, err := conn.ExecContext(t.Context(), `UPDATE leads SET closed_at = ? WHERE session_id = ?`, at.UnixMilli(), sessionID)
	require.NoError(t, err)
}

// markAnswered marks the answers in flight to ids read, as the lead's
// message delivering them would.
func (f questionFixture) markAnswered(t *testing.T, ids ...int64) {
	t.Helper()
	var read []session.AnswerRead
	for _, id := range ids {
		q, err := f.store.GetQuestion(t.Context(), id)
		require.NoError(t, err)
		read = append(read, session.AnswerRead{QuestionID: id, SentAt: q.AnswerSentAt})
	}
	f.markRead(t, read...)
}

func (f questionFixture) markRead(t *testing.T, read ...session.AnswerRead) {
	t.Helper()
	tx, err := f.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, f.store.MarkQuestionsRead(t.Context(), tx, read, time.Unix(400, 0)))
	require.NoError(t, tx.Commit())
}

// dismiss dismisses id as a lead that read the dismissal would.
func (f questionFixture) dismiss(t *testing.T, id int64) {
	t.Helper()
	require.NoError(t, f.store.BeginDismissal(t.Context(), id, "not needed", time.Unix(320, 0)))
	f.markAnswered(t, id)
}

func TestAQuestionIsStoredOpenWithItsLead(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)

	q := f.ask(t, "Which branch?")

	require.NotZero(t, q.ID)
	require.Equal(t, session.LeadQuestion{
		ID: q.ID, LeadSessionID: f.lead.ID, ChiefSessionID: f.chief.ID, Body: "Which branch?",
		State: session.QuestionOpen, CreatedAt: 100_000, UpdatedAt: 100_000,
		Handle: "fix-the-leak", LeadTitle: f.lead.Title, Command: "grill", Interactive: true,
	}, q)
	got, err := f.store.GetQuestion(t.Context(), q.ID)
	require.NoError(t, err)
	require.Equal(t, q, got)
}

func TestAskingFromASessionThatIsntALeadFails(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)

	_, err := f.store.CreateQuestion(t.Context(), f.chief.ID, "Which branch?", time.Unix(100, 0))

	require.ErrorIs(t, err, session.ErrNotALead)
}

func TestGettingAMissingQuestionFails(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)

	_, err := f.store.GetQuestion(t.Context(), 99)

	require.ErrorIs(t, err, session.ErrQuestionNotFound)
}

func TestAQuestionNoticeIsClaimedOnce(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	first, second := f.ask(t, "one"), f.ask(t, "two")

	undelivered, err := f.store.ListUndeliveredQuestions(t.Context(), f.chief.ID)
	require.NoError(t, err)
	require.Len(t, undelivered, 2)
	require.Equal(t, first.ID, undelivered[0].ID, "oldest first")

	require.Equal(t, []int64{first.ID}, f.claim(t, first.ID))
	require.Empty(t, f.claim(t, first.ID), "a second claim wins nothing")

	undelivered, err = f.store.ListUndeliveredQuestions(t.Context(), f.chief.ID)
	require.NoError(t, err)
	require.Len(t, undelivered, 1)
	require.Equal(t, second.ID, undelivered[0].ID)
	got, err := f.store.GetQuestion(t.Context(), first.ID)
	require.NoError(t, err)
	require.Equal(t, int64(200_000), got.NotifiedAt)
}

func TestAnAnswerInFlightBecomesAnsweredWhenTheLeadGetsIt(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	q := f.ask(t, "Which branch?")
	ctx := t.Context()

	require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "main", time.Unix(300, 0)))
	got, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionOpen, got.State, "open until the lead reads it")
	require.Equal(t, "main", got.Answer)
	require.Equal(t, int64(300_000), got.AnswerSentAt)

	f.markAnswered(t, q.ID)

	got, err = f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionAnswered, got.State)
	require.Equal(t, int64(400_000), got.ResolvedAt)
	require.Equal(t, "main", got.Answer)
}

func TestReturningAnAnswerRestoresTheQuestionsEarlierState(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		proposal string
		want     session.QuestionState
	}{
		"open":     {want: session.QuestionOpen},
		"proposed": {proposal: "main", want: session.QuestionProposed},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newQuestionFixture(t)
			q := f.ask(t, "Which branch?")
			ctx := t.Context()
			if tc.proposal != "" {
				require.NoError(t, f.store.ProposeAnswer(ctx, q.ID, tc.proposal, ""))
			}
			require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "main", time.Unix(300, 0)))

			returned, err := f.store.ReturnAnswer(ctx, q.ID, 300_000)
			require.NoError(t, err)
			require.True(t, returned)

			got, err := f.store.GetQuestion(ctx, q.ID)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.State)
			require.Equal(t, tc.proposal, got.Proposal)
			require.Empty(t, got.Answer)
			require.Zero(t, got.AnswerSentAt)
			require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "dev", time.Unix(310, 0)), "it can be answered again")
		})
	}
}

func TestReturningADismissalRestoresTheQuestionsEarlierState(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		proposal string
		want     session.QuestionState
	}{
		"open":     {want: session.QuestionOpen},
		"proposed": {proposal: "main", want: session.QuestionProposed},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newQuestionFixture(t)
			q := f.ask(t, "Which branch?")
			ctx := t.Context()
			if tc.proposal != "" {
				require.NoError(t, f.store.ProposeAnswer(ctx, q.ID, tc.proposal, ""))
			}
			require.NoError(t, f.store.BeginDismissal(ctx, q.ID, "not needed", time.Unix(300, 0)))

			_, err := f.store.ReturnAnswer(ctx, q.ID, 300_000)
			require.NoError(t, err)

			got, err := f.store.GetQuestion(ctx, q.ID)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.State)
			require.Equal(t, tc.proposal, got.Proposal)
			require.False(t, got.Dismissal)
			require.Zero(t, got.AnswerSentAt)
			require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "dev", time.Unix(310, 0)), "it can be answered again")
		})
	}
}

func TestAnAnswerIsNeverReadAsADismissalWhateverItsText(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	q := f.ask(t, "Which branch?")
	ctx := t.Context()
	require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "\x1emain", time.Unix(300, 0)))

	got, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.False(t, got.Dismissal)
	require.Equal(t, "\x1emain", got.Answer)
	f.markAnswered(t, q.ID)
	got, err = f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionAnswered, got.State)
}

func TestReturningAnEarlierAnswerLeavesALaterOneInFlight(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	q := f.ask(t, "Which branch?")
	ctx := t.Context()
	require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "main", time.Unix(300, 0)))
	_, err := f.store.ReturnAnswer(ctx, q.ID, 300_000)
	require.NoError(t, err)
	require.NoError(t, f.store.BeginDismissal(ctx, q.ID, "not needed", time.Unix(310, 0)))

	returned, err := f.store.ReturnAnswer(ctx, q.ID, 300_000)
	require.NoError(t, err)
	require.False(t, returned)

	got, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, int64(310_000), got.AnswerSentAt, "the dismissal sent since stays in flight")
	require.True(t, got.Dismissal)
}

func TestReturningAnAnswerTheLeadReadChangesNothing(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	q := f.ask(t, "Which branch?")
	ctx := t.Context()
	require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "main", time.Unix(300, 0)))
	f.markAnswered(t, q.ID)

	returned, err := f.store.ReturnAnswer(ctx, q.ID, 300_000)
	require.NoError(t, err)
	require.False(t, returned)

	got, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionAnswered, got.State)
	require.Equal(t, "main", got.Answer)
}

func TestQuestionChangesAreRefusedByState(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		setup  func(t *testing.T, f questionFixture, id int64)
		change func(ctx context.Context, f questionFixture, id int64) error
		want   error
	}{
		"answering an answer in flight": {
			setup: beginAnswer,
			change: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.BeginAnswer(ctx, id, "dev", time.Unix(310, 0))
			},
			want: session.ErrAnswerInFlight,
		},
		"proposing for an answer in flight": {
			setup: beginAnswer,
			change: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.ProposeAnswer(ctx, id, "dev", "")
			},
			want: session.ErrAnswerInFlight,
		},
		"dismissing an answer in flight": {
			setup: beginAnswer,
			change: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.BeginDismissal(ctx, id, "not needed", time.Unix(320, 0))
			},
			want: session.ErrAnswerInFlight,
		},
		"answering an answered question": {
			setup: func(t *testing.T, f questionFixture, id int64) {
				beginAnswer(t, f, id)
				f.markAnswered(t, id)
			},
			change: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.BeginAnswer(ctx, id, "dev", time.Unix(310, 0))
			},
			want: session.ErrQuestionResolved,
		},
		"proposing for a dismissed question": {
			setup: func(t *testing.T, f questionFixture, id int64) {
				f.dismiss(t, id)
			},
			change: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.ProposeAnswer(ctx, id, "dev", "")
			},
			want: session.ErrQuestionResolved,
		},
		"answering a missing question": {
			setup: func(*testing.T, questionFixture, int64) {},
			change: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.BeginAnswer(ctx, id+100, "dev", time.Unix(310, 0))
			},
			want: session.ErrQuestionNotFound,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newQuestionFixture(t)
			q := f.ask(t, "Which branch?")
			tt.setup(t, f, q.ID)

			require.ErrorIs(t, tt.change(t.Context(), f, q.ID), tt.want)
		})
	}
}

func beginAnswer(t *testing.T, f questionFixture, id int64) {
	t.Helper()
	require.NoError(t, f.store.BeginAnswer(t.Context(), id, "main", time.Unix(300, 0)))
}

func TestProposingAndDismissing(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	q := f.ask(t, "Which branch?")
	ctx := t.Context()

	require.NoError(t, f.store.ProposeAnswer(ctx, q.ID, "main", ""))
	got, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionProposed, got.State)
	require.Equal(t, "main", got.Proposal)

	require.NoError(t, f.store.BeginDismissal(ctx, q.ID, "not needed", time.Unix(320, 0)))
	got, err = f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionProposed, got.State, "proposed until the lead reads the dismissal")
	require.True(t, got.Dismissal)
	require.Equal(t, "not needed", got.Answer)

	f.markAnswered(t, q.ID)
	got, err = f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionDismissed, got.State)
	require.Equal(t, int64(400_000), got.ResolvedAt)
	require.Equal(t, "not needed", got.Answer)
}

func TestAHeldWakeKeepsItsFirstTimeAndLatestReason(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	q := f.ask(t, "Which branch?")
	ctx := t.Context()

	changed, err := f.store.HoldQuestionWakes(ctx, []int64{q.ID}, time.Unix(500, 0), session.WakeHeldDraft)
	require.NoError(t, err)
	require.Equal(t, []int64{q.ID}, changed, "a first hold changes the question")
	held, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)

	changed, err = f.store.HoldQuestionWakes(ctx, []int64{q.ID}, time.Unix(550, 0), session.WakeHeldDraft)
	require.NoError(t, err)
	require.Empty(t, changed, "the same reason again changes nothing")

	changed, err = f.store.HoldQuestionWakes(ctx, []int64{q.ID}, time.Unix(600, 0), session.WakeHeldBudget)
	require.NoError(t, err)
	require.Equal(t, []int64{q.ID}, changed, "a new reason changes the question")

	got, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, int64(500_000), got.WakeHeldAt, "the first refusal's time is kept")
	require.Equal(t, session.WakeHeldBudget, got.WakeHeldReason, "the latest reason shows")
	require.Equal(t, session.WakeHeldDraft, held.WakeHeldReason)
	require.Greater(t, got.UpdatedAt, held.UpdatedAt, "readers see the newer copy")
}

func TestListInFlightAnswers(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	inFlight, idle, answered := f.ask(t, "one"), f.ask(t, "two"), f.ask(t, "three")
	ctx := t.Context()
	require.NoError(t, f.store.BeginAnswer(ctx, inFlight.ID, "a", time.Unix(300, 0)))
	require.NoError(t, f.store.BeginAnswer(ctx, answered.ID, "c", time.Unix(300, 0)))
	f.markAnswered(t, answered.ID)

	got, err := f.store.ListInFlightAnswers(ctx, f.chief.ID)
	require.NoError(t, err)

	require.Len(t, got, 1)
	require.Equal(t, inFlight.ID, got[0].ID)
	require.NotEqual(t, idle.ID, got[0].ID)
}

func TestAStaleReadLeavesALaterAnswerInFlight(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	q := f.ask(t, "Which branch?")
	require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "Use main.", time.UnixMilli(300_000)))
	returned, err := f.store.ReturnAnswer(ctx, q.ID, 300_000)
	require.NoError(t, err)
	require.True(t, returned)
	require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "Use dev.", time.UnixMilli(310_000)))

	// The first answer's message commits after the second was sent.
	f.markRead(t, session.AnswerRead{QuestionID: q.ID, SentAt: 300_000})

	got, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionOpen, got.State)
	require.Equal(t, int64(310_000), got.AnswerSentAt, "the second answer is still in flight")
	require.Equal(t, "Use dev.", got.Answer)
}

func TestQuestionStatesAndVerdictsKnowTheirValues(t *testing.T) {
	t.Parallel()
	states := map[session.QuestionState]bool{
		session.QuestionOpen: true, session.QuestionProposed: true, session.QuestionAnswered: true, session.QuestionDismissed: true,
		"": false, "closed": false,
	}
	for s, want := range states {
		require.Equal(t, want, s.Valid(), "state %q", s)
	}
	verdicts := map[session.ChiefVerdict]bool{
		session.ChiefVerdictNone: true, session.ChiefVerdictAnswered: true, session.ChiefVerdictProposed: true, session.ChiefVerdictDismissed: true,
		"open": false,
	}
	for v, want := range verdicts {
		require.Equal(t, want, v.Valid(), "verdict %q", v)
	}
}

func TestListLeadQuestionsReturnsOneLeadsQuestionsOldestFirst(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	later, err := f.store.CreateQuestion(t.Context(), f.lead.ID, "Ship it?", time.Unix(300, 0))
	require.NoError(t, err)
	earlier, err := f.store.CreateQuestion(t.Context(), f.lead.ID, "Which pool?", time.Unix(200, 0))
	require.NoError(t, err)
	_, err = f.store.CreateChiefAsk(t.Context(), f.chief.ID, "Elsewhere?", "", time.Unix(250, 0))
	require.NoError(t, err)

	got, err := f.store.ListLeadQuestions(t.Context(), f.lead.ID)

	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, []int64{earlier.ID, later.ID}, []int64{got[0].ID, got[1].ID})
	require.Equal(t, "Which pool?", got[0].Body)
	require.Equal(t, session.QuestionOpen, got[0].State)
}
