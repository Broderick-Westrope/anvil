package session_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestTheChiefsFirstActionIsItsVerdict(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		act         func(ctx context.Context, f questionFixture, id int64) error
		wantVerdict session.ChiefVerdict
		wantReason  string
	}{
		"the chief answers": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.BeginChiefAnswer(ctx, id, "main", "the plan says main", time.Unix(300, 0))
			},
			wantVerdict: session.ChiefVerdictAnswered, wantReason: "the plan says main",
		},
		"the chief proposes, then answers": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				if err := f.store.ProposeAnswer(ctx, id, "main", "unsure which branch"); err != nil {
					return err
				}
				return f.store.BeginChiefAnswer(ctx, id, "main", "approved", time.Unix(300, 0))
			},
			wantVerdict: session.ChiefVerdictProposed, wantReason: "unsure which branch",
		},
		"the chief proposes twice": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				if err := f.store.ProposeAnswer(ctx, id, "main", "first"); err != nil {
					return err
				}
				return f.store.ProposeAnswer(ctx, id, "dev", "second")
			},
			wantVerdict: session.ChiefVerdictProposed, wantReason: "first",
		},
		"the chief dismisses": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.BeginDismissal(ctx, id, "not needed", time.Unix(300, 0))
			},
			wantVerdict: session.ChiefVerdictDismissed, wantReason: "not needed",
		},
		"a person answers": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				return f.store.BeginAnswer(ctx, id, "main", time.Unix(300, 0))
			},
		},
		"a person's answer comes back and the chief answers": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				if err := f.store.BeginAnswer(ctx, id, "main", time.Unix(300, 0)); err != nil {
					return err
				}
				if _, err := f.store.ReturnAnswer(ctx, id, 300_000); err != nil {
					return err
				}
				return f.store.BeginChiefAnswer(ctx, id, "dev", "", time.Unix(310, 0))
			},
			wantVerdict: session.ChiefVerdictAnswered,
		},
		"the chief's answer comes back and it dismisses": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				if err := f.store.BeginChiefAnswer(ctx, id, "main", "obvious", time.Unix(300, 0)); err != nil {
					return err
				}
				if _, err := f.store.ReturnAnswer(ctx, id, 300_000); err != nil {
					return err
				}
				return f.store.BeginDismissal(ctx, id, "moot", time.Unix(310, 0))
			},
			wantVerdict: session.ChiefVerdictDismissed, wantReason: "moot",
		},
		"the chief's answer comes back and it proposes": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				if err := f.store.BeginChiefAnswer(ctx, id, "main", "obvious", time.Unix(300, 0)); err != nil {
					return err
				}
				if _, err := f.store.ReturnAnswer(ctx, id, 300_000); err != nil {
					return err
				}
				return f.store.ProposeAnswer(ctx, id, "dev", "ask Brodie")
			},
			wantVerdict: session.ChiefVerdictProposed, wantReason: "ask Brodie",
		},
		"a refused answer sets nothing": {
			act: func(ctx context.Context, f questionFixture, id int64) error {
				if err := f.store.BeginAnswer(ctx, id, "main", time.Unix(300, 0)); err != nil {
					return err
				}
				err := f.store.BeginChiefAnswer(ctx, id, "dev", "late", time.Unix(310, 0))
				if errors.Is(err, session.ErrAnswerInFlight) {
					return nil
				}
				return fmt.Errorf("want ErrAnswerInFlight, got %w", err)
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newQuestionFixture(t)
			q := f.ask(t, "Which branch?")

			require.NoError(t, tc.act(t.Context(), f, q.ID))

			got, err := f.store.GetQuestion(t.Context(), q.ID)
			require.NoError(t, err)
			require.Equal(t, tc.wantVerdict, got.ChiefVerdict)
			require.Equal(t, tc.wantReason, got.ChiefReason)
		})
	}
}

func TestAChiefAnswerIsAnAnswer(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	q := f.ask(t, "Which branch?")
	ctx := t.Context()

	require.NoError(t, f.store.BeginChiefAnswer(ctx, q.ID, "main", "why", time.Unix(300, 0)))
	require.ErrorIs(t, f.store.BeginChiefAnswer(ctx, q.ID, "dev", "", time.Unix(310, 0)), session.ErrAnswerInFlight)
	f.markAnswered(t, q.ID)

	got, err := f.store.GetQuestion(ctx, q.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionAnswered, got.State)
	require.Equal(t, "main", got.Answer)
	require.False(t, got.Dismissal)
	require.Equal(t, int64(300_000), got.AnswerSentAt)
}

func TestListQuestions(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()
	ask := func(body string, at int64) session.LeadQuestion {
		t.Helper()
		q, err := f.store.CreateQuestion(ctx, f.lead.ID, body, time.UnixMilli(at))
		require.NoError(t, err)
		return q
	}
	open := ask("open", 1000)
	answered := ask("answered", 2000)
	require.NoError(t, f.store.BeginChiefAnswer(ctx, answered.ID, "a", "sure", time.Unix(300, 0)))
	f.markAnswered(t, answered.ID)
	proposed := ask("proposed", 3000)
	require.NoError(t, f.store.ProposeAnswer(ctx, proposed.ID, "p", ""))
	dismissed := ask("dismissed", 3000)
	f.dismiss(t, dismissed.ID)

	other := newQuestionFixture(t)
	_, err := other.store.CreateQuestion(ctx, other.lead.ID, "elsewhere", time.UnixMilli(5000))
	require.NoError(t, err)

	ids := func(qs []session.LeadQuestion) []int64 {
		var out []int64
		for _, q := range qs {
			out = append(out, q.ID)
		}
		return out
	}
	tests := map[string]struct {
		filter session.QuestionFilter
		want   []int64
	}{
		"all, newest first": {
			filter: session.QuestionFilter{ChiefSessionID: f.chief.ID, Limit: 10},
			want:   []int64{dismissed.ID, proposed.ID, answered.ID, open.ID},
		},
		"by state": {
			filter: session.QuestionFilter{ChiefSessionID: f.chief.ID, State: session.QuestionAnswered, Limit: 10},
			want:   []int64{answered.ID},
		},
		"by verdict": {
			filter: session.QuestionFilter{ChiefSessionID: f.chief.ID, ChiefVerdict: session.ChiefVerdictDismissed, Limit: 10},
			want:   []int64{dismissed.ID},
		},
		"since, inclusive": {
			filter: session.QuestionFilter{ChiefSessionID: f.chief.ID, Since: 2000, Limit: 10},
			want:   []int64{dismissed.ID, proposed.ID, answered.ID},
		},
		"limited": {
			filter: session.QuestionFilter{ChiefSessionID: f.chief.ID, Limit: 1},
			want:   []int64{dismissed.ID},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := f.store.ListQuestions(t.Context(), tc.filter)
			require.NoError(t, err)
			require.Equal(t, tc.want, ids(got))
		})
	}

	got, err := f.store.ListQuestions(ctx, session.QuestionFilter{ChiefSessionID: f.chief.ID, State: session.QuestionAnswered, Limit: 10})
	require.NoError(t, err)
	require.Equal(t, session.ChiefVerdictAnswered, got[0].ChiefVerdict)
	require.Equal(t, "sure", got[0].ChiefReason)
	require.Equal(t, "fix-the-leak", got[0].Handle)
}

func TestListQuestionsLimit(t *testing.T) {
	t.Parallel()
	f := newQuestionFixture(t)
	ctx := t.Context()

	_, err := f.store.ListQuestions(ctx, session.QuestionFilter{ChiefSessionID: f.chief.ID})
	require.ErrorIs(t, err, session.ErrQuestionListLimit)

	for i := range session.MaxQuestionListLimit + 1 {
		_, err := f.store.CreateQuestion(ctx, f.lead.ID, "q", time.UnixMilli(int64(i)))
		require.NoError(t, err)
	}
	got, err := f.store.ListQuestions(ctx, session.QuestionFilter{ChiefSessionID: f.chief.ID, Limit: session.MaxQuestionListLimit + 1})
	require.NoError(t, err)
	require.Len(t, got, session.MaxQuestionListLimit, "capped")
}
