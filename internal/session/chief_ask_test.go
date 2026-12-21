package session_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestAChiefAskIsTheChiefsOwnNotifiedQuestion(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()

	open, err := f.store.CreateChiefAsk(ctx, f.chief.ID, "Point the PR at v0.1.1?\n\nIt's on v0.1.0.", "", time.Unix(100, 0))
	require.NoError(t, err)
	proposed, err := f.store.CreateChiefAsk(ctx, f.chief.ID, "Tag v0.1.1?", "Yes, after CI.", time.Unix(101, 0))
	require.NoError(t, err)
	lead := f.ask(t, "Which branch?")

	require.True(t, open.IsChiefAsk())
	require.False(t, lead.IsChiefAsk())
	require.Equal(t, session.QuestionOpen, open.State)
	require.Equal(t, session.QuestionProposed, proposed.State)
	require.Equal(t, "Yes, after CI.", proposed.Proposal)
	require.Equal(t, int64(100_000), open.NotifiedAt, "it never comes back to the chief as a notice")
	require.Equal(t, session.ChiefVerdictNone, proposed.ChiefVerdict)

	undelivered, err := f.store.ListUndeliveredQuestions(ctx, f.chief.ID)
	require.NoError(t, err)
	require.Len(t, undelivered, 1)
	require.Equal(t, lead.ID, undelivered[0].ID)

	asks, err := f.store.ListChiefAsks(ctx, f.chief.ID)
	require.NoError(t, err)
	require.Equal(t, []int64{open.ID, proposed.ID}, []int64{asks[0].ID, asks[1].ID})
	require.Len(t, asks, 2)

	leads, err := f.store.ChiefLeads(ctx, f.chief.ID, false)
	require.NoError(t, err)
	require.Len(t, leads, 1)
	require.Len(t, leads[0].Questions, 1, "an ask nests in no lead")
}

func TestAChiefAskNeedsASession(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)

	_, err := f.store.CreateChiefAsk(t.Context(), "no-such-session", "Tag it?", "", time.Unix(100, 0))
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestResolvingAChiefAskOnlyChangesAnOpenAsk(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	answered, err := f.store.CreateChiefAsk(ctx, f.chief.ID, "Tag it?", "", time.Unix(100, 0))
	require.NoError(t, err)
	dismissed, err := f.store.CreateChiefAsk(ctx, f.chief.ID, "Nudge the reviewer?", "Yes.", time.Unix(100, 0))
	require.NoError(t, err)
	lead := f.ask(t, "Which branch?")

	changed, err := f.store.ResolveChiefAsk(ctx, answered.ID, false, "yes", time.Unix(200, 0))
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = f.store.ResolveChiefAsk(ctx, dismissed.ID, true, "moot", time.Unix(200, 0))
	require.NoError(t, err)
	require.True(t, changed)

	got, err := f.store.GetQuestion(ctx, answered.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionAnswered, got.State)
	require.Equal(t, "yes", got.Answer)
	require.Equal(t, int64(200_000), got.ResolvedAt)
	require.Zero(t, got.AnswerSentAt, "nothing is in flight to a lead")
	require.Greater(t, got.UpdatedAt, answered.UpdatedAt)
	got, err = f.store.GetQuestion(ctx, dismissed.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionDismissed, got.State)
	require.True(t, got.Dismissal)
	require.Equal(t, "moot", got.Answer)

	changed, err = f.store.ResolveChiefAsk(ctx, answered.ID, true, "", time.Unix(300, 0))
	require.NoError(t, err)
	require.False(t, changed, "a resolved ask stays as it was")
	changed, err = f.store.ResolveChiefAsk(ctx, lead.ID, false, "main", time.Unix(300, 0))
	require.NoError(t, err)
	require.False(t, changed, "a lead's question isn't an ask")

	asks, err := f.store.ListChiefAsks(ctx, f.chief.ID)
	require.NoError(t, err)
	require.Empty(t, asks)
}
