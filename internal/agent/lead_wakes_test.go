package agent

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func chiefWakeAgent(env fakeEnv, model fantasy.LanguageModel, store *jobevents.Store) *sessionAgent {
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 10000}}
	return NewSessionAgent(SessionAgentOptions{
		LargeModel: m, SmallModel: m, SystemPrompt: "system", IsYolo: true,
		Sessions: env.sessions, Messages: env.messages, JobEvents: store,
		ShellWakes: func() bool { return false }, LeadWakeBudget: true,
	}).(*sessionAgent)
}

var leadNoticeSeq atomic.Int64

// leadNotice queues a waking notice from lead for sessionID. Updates need
// no row to claim, so they stand in for questions and results here.
func leadNotice(store *jobevents.Store, sessionID, lead string) {
	store.AddChildResult(jobevents.ChildResult{
		CallID: fmt.Sprintf("%s-%s-%d", sessionID, lead, leadNoticeSeq.Add(1)), Kind: jobevents.ResultUpdate,
		SessionID: sessionID, Source: lead, Text: "- update from " + lead, Wake: jobevents.WakeFree,
	})
}

func wake(t *testing.T, a SessionAgent, sessionID string) error {
	t.Helper()
	_, err := a.RunWake(dispatchCtx(t), SessionAgentCall{SessionID: sessionID, NonInteractive: true}, allowWake)
	return err
}

func TestEachLeadWakesTheChiefThreeTimesPastAnEsc(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)
	a.Cancel(sess.ID)

	for i := range maxLeadWakes {
		leadNotice(store, sess.ID, "lead-a")
		require.NoError(t, wake(t, a, sess.ID), "wake %d", i+1)
	}
	leadNotice(store, sess.ID, "lead-a")
	require.ErrorIs(t, wake(t, a, sess.ID), ErrWakeNotAllowed, "lead-a's budget is spent")

	leadNotice(store, sess.ID, "lead-b")
	require.NoError(t, wake(t, a, sess.ID), "lead-b has its own budget")
}

func TestASpentLeadBudgetHoldsWakesWhateverWakeOnEventSays(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)
	a.shellWakes = func() bool { return true }

	for i := range maxLeadWakes {
		leadNotice(store, sess.ID, "lead-a")
		require.NoError(t, wake(t, a, sess.ID), "wake %d", i+1)
	}
	leadNotice(store, sess.ID, "lead-a")
	require.ErrorIs(t, wake(t, a, sess.ID), ErrWakeNotAllowed, "the shell cap doesn't take over")
}

// Not parallel: it captures the default logger.
func TestAWakeRefusedPastTheLeadBudgetLogsTheNoticeItHolds(t *testing.T) {
	logs := captureLogs(t)
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)

	for range maxLeadWakes {
		leadNotice(store, sess.ID, "lead-a")
		require.NoError(t, wake(t, a, sess.ID))
	}
	require.NotContains(t, logs.String(), "Wake refused")
	leadNotice(store, sess.ID, "lead-a")
	require.ErrorIs(t, wake(t, a, sess.ID), ErrWakeNotAllowed)
	require.Contains(t, logs.String(), "Wake refused with a lead's notice waiting")
}

func TestTheChiefsWakesAreCappedPerUserInput(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)

	for i := range maxChiefWakes {
		leadNotice(store, sess.ID, fmt.Sprintf("lead-%d", i))
		require.NoError(t, wake(t, a, sess.ID), "wake %d", i+1)
	}
	leadNotice(store, sess.ID, "lead-new")
	require.ErrorIs(t, wake(t, a, sess.ID), ErrWakeNotAllowed, "the session cap holds every lead back")

	_, err = a.Run(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, Prompt: "hi", NonInteractive: true})
	require.NoError(t, err)
	leadNotice(store, sess.ID, "lead-0")
	require.NoError(t, wake(t, a, sess.ID), "user input resets both budgets")
}

func TestOnlyAWakesFirstDeliveryCharges(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)

	leadNotice(store, sess.ID, "lead-a")
	leadNotice(store, sess.ID, "lead-b")
	require.NoError(t, wake(t, a, sess.ID))

	counts, _ := a.leadWakes.Get(sess.ID)
	require.Equal(t, map[string]int{"lead-a": 1, "lead-b": 1}, counts, "one wake for each lead whose notice it claimed")
}

func TestOnlyTheChiefChargesLeadWakes(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Session", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)
	a.leadWakeBudget = false
	a.shellWakes = func() bool { return true }

	leadNotice(store, sess.ID, "lead-a")
	require.NoError(t, wake(t, a, sess.ID))

	_, charged := a.leadWakes.Get(sess.ID)
	require.False(t, charged, "a session without the lead budget keeps no counts")
}

func TestAWakeChargesEachLeadOnceAndNeverForANoticeThatDoesntWake(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)
	var questionsChanged atomic.Int32
	a.onQuestionsChanged = func(context.Context, []int64) { questionsChanged.Add(1) }

	leadNotice(store, sess.ID, "lead-a")
	leadNotice(store, sess.ID, "lead-a")
	store.AddChildResult(jobevents.ChildResult{
		CallID: "quiet-" + sess.ID, Kind: jobevents.ResultUpdate, SessionID: sess.ID, Source: "lead-c",
		Text: "- update from lead-c", Wake: jobevents.WakeNever,
	})
	require.NoError(t, wake(t, a, sess.ID))

	counts, _ := a.leadWakes.Get(sess.ID)
	require.Equal(t, map[string]int{"lead-a": 1}, counts)
	require.Zero(t, questionsChanged.Load(), "no question was delivered")
}

func TestAPausedQueueHoldsTheChiefsWakes(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	model := &dispatchModel{}
	a := chiefWakeAgent(env, model, store)
	a.admission.mu.Lock()
	a.admission.userQueue(sess.ID).paused = true
	a.admission.mu.Unlock()

	leadNotice(store, sess.ID, "lead-a")
	require.ErrorIs(t, wake(t, a, sess.ID), ErrWakeNotAllowed)
	require.Zero(t, model.promptCount())
}

func TestAPausedQueueDoesntHoldOtherSessionsWakes(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := wakeAgentWith(env, &dispatchModel{}, store, false).(*sessionAgent)
	a.admission.mu.Lock()
	a.admission.userQueue(sess.ID).paused = true
	a.admission.mu.Unlock()

	leadNotice(store, sess.ID, "child")
	require.NoError(t, wake(t, a, sess.ID))
}

func TestARefusedWakeRecordsItsPendingQuestions(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	a := chiefWakeAgent(f.env, &dispatchModel{}, f.store)
	a.admission.mu.Lock()
	a.admission.userQueue(f.chief.ID).paused = true
	a.admission.mu.Unlock()

	require.ErrorIs(t, wake(t, a, f.chief.ID), ErrWakeNotAllowed)

	require.NotZero(t, f.question(t, id).WakeHeldAt)
	require.Equal(t, session.QuestionOpen, f.question(t, id).State)
}

func TestUnpausingTheChiefsQueueTriggersTheWaker(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	triggered := make(chan string, 1)
	f.c.onIdle = func(id string) { triggered <- id }

	f.c.SetQueuePaused(f.chief.ID, false)

	require.Equal(t, f.chief.ID, <-triggered)
}

func TestOnlyUnpausingTheChiefsQueueTriggersTheWaker(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	triggered := make(chan string, 3)
	f.c.onIdle = func(id string) { triggered <- id }
	other, err := f.env.sessions.Create(t.Context(), "Other", t.TempDir())
	require.NoError(t, err)

	f.c.SetQueuePaused(f.chief.ID, true)
	f.c.SetQueuePaused(other.ID, false)

	require.Empty(t, triggered)
}

func TestAWakeTheWakerHeldRecordsTheChiefsPendingQuestions(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	other, err := f.env.sessions.Create(t.Context(), "Other", t.TempDir())
	require.NoError(t, err)

	f.c.HoldWake(t.Context(), other.ID)
	require.Zero(t, f.question(t, id).WakeHeldAt, "only the chief's wakes are recorded")

	f.c.HoldWake(t.Context(), f.chief.ID)
	require.NotZero(t, f.question(t, id).WakeHeldAt)
	require.Equal(t, session.QuestionOpen, f.question(t, id).State)
}

func TestAProcessThatIsntTheChiefRecordsNoHeldWakes(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	f.c.cfg.Overrides().ChiefSessionID = ""

	f.c.HoldWake(t.Context(), f.chief.ID)

	require.Zero(t, f.question(t, id).WakeHeldAt)
}

func TestAShellEventWakesTheChiefWithNoLeadNoticeWaiting(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, owners := newJobEventsStore()
	owners.set("J01", sess.ID)
	model := &dispatchModel{}
	a := chiefWakeAgent(env, model, store)
	a.shellWakes = func() bool { return true }

	store.JobCompleted(completedJob("J01", sess.ID), "tail")

	require.NoError(t, wake(t, a, sess.ID), "no lead's budget is spent")
	require.Equal(t, 1, model.promptCount())
}
