package session_test

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestEveryQuestionChangeMovesUpdatedAtForward(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	q := f.ask(t, "Which branch?")
	require.Equal(t, q.CreatedAt, q.UpdatedAt)
	last := q.UpdatedAt
	forward := func(what string) {
		t.Helper()
		got, err := f.store.GetQuestion(ctx, q.ID)
		require.NoError(t, err)
		require.Greater(t, got.UpdatedAt, last, what)
		last = got.UpdatedAt
	}

	require.NoError(t, f.store.ProposeAnswer(ctx, q.ID, "main", "unsure"))
	forward("a proposal")
	require.NoError(t, f.store.ProposeAnswer(ctx, q.ID, "dev", "still unsure"))
	forward("a second proposal")
	// An answer stamped far ahead, so the return after it, stamped now,
	// must still move forward.
	future := time.Now().Add(24 * time.Hour)
	require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "main", future))
	forward("an answer sent")
	returned, err := f.store.ReturnAnswer(ctx, q.ID, future.UnixMilli())
	require.NoError(t, err)
	require.True(t, returned)
	forward("an answer returned unread, on a clock behind the last change")
	require.NoError(t, f.store.BeginAnswer(ctx, q.ID, "dev", time.Unix(100, 0)))
	forward("a second answer stamped in the past")
	tx, err := f.conn.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, f.store.MarkQuestionsRead(ctx, tx, []session.AnswerRead{{QuestionID: q.ID, SentAt: 100_000}}, time.Unix(100, 0)))
	require.NoError(t, tx.Commit())
	forward("the answer read")
}
