package agent

import (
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
