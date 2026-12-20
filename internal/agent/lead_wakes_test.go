package agent

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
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

func TestEachLeadsResultsWakeTheChiefWithinItsBudgetPastAnEsc(t *testing.T) {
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
	require.Equal(t, map[string]leadWakeCount{"lead-a": {results: 1}, "lead-b": {results: 1}}, counts, "one wake for each lead whose notice it claimed")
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
	require.Equal(t, map[string]leadWakeCount{"lead-a": {results: 1}}, counts)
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
	require.Equal(t, session.WakeHeldPaused, f.question(t, id).WakeHeldReason)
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
	require.Equal(t, session.WakeHeldDraft, f.question(t, id).WakeHeldReason)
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

// spendResultBudgets uses up the chief's result budgets in sessionID: the
// session cap through other leads, and lead's own budget.
func spendResultBudgets(t *testing.T, a *sessionAgent, store *jobevents.Store, sessionID, lead string) {
	t.Helper()
	for i := range maxLeadWakes {
		leadNotice(store, sessionID, lead)
		require.NoError(t, wake(t, a, sessionID), "result wake %d", i+1)
	}
	for i := maxLeadWakes; i < maxChiefWakes; i++ {
		leadNotice(store, sessionID, fmt.Sprintf("other-%d", i))
		require.NoError(t, wake(t, a, sessionID), "result wake %d", i+1)
	}
	leadNotice(store, sessionID, "lead-new")
	require.ErrorIs(t, wake(t, a, sessionID), ErrWakeNotAllowed, "the result budgets are spent")
}

func TestQuestionsWakeTheChiefPastSpentResultBudgets(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	model := &dispatchModel{}
	a := chiefWakeAgent(f.env, model, f.store)
	spendResultBudgets(t, a, f.store, f.chief.ID, f.leadID)
	before := model.promptCount()

	for i := range 4 {
		id := f.ask(t, fmt.Sprintf("Question %d?", i+1))
		require.NoError(t, wake(t, a, f.chief.ID), "question %d", i+1)
		require.NotZero(t, f.question(t, id).NotifiedAt, "question %d reached the chief", i+1)
		require.Zero(t, f.question(t, id).WakeHeldAt, "question %d wasn't held", i+1)
	}
	require.Equal(t, before+4, model.promptCount(), "one wake for each question")
	count, _ := a.exemptWakes.Get(f.chief.ID)
	require.Equal(t, maxChiefWakes, count, "question wakes use none of the session cap")
}

func TestAQuestionWakesTheChiefPastAnEsc(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	a := chiefWakeAgent(f.env, &dispatchModel{}, f.store)
	a.Cancel(f.chief.ID)

	id := f.ask(t, "Which branch?")
	require.NoError(t, wake(t, a, f.chief.ID))
	require.NotZero(t, f.question(t, id).NotifiedAt)
}

// heldNotices subscribes a to a broker and returns its notifications.
func heldNotices(t *testing.T, a *sessionAgent) <-chan pubsub.Event[notify.Notification] {
	t.Helper()
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	a.notify = broker
	return broker.Subscribe(t.Context())
}

// askAndWake asks n questions from f's lead, waking a after each.
func askAndWake(t *testing.T, f *leadQuestionFixture, a *sessionAgent, n int) {
	t.Helper()
	for i := range n {
		f.ask(t, fmt.Sprintf("Again %d?", i+1))
		require.NoError(t, wake(t, a, f.chief.ID), "question %d", i+1)
	}
}

// Not parallel: it captures the default logger.
func TestAWakeLogsWhatWokeIt(t *testing.T) {
	logs := captureLogs(t)
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)

	leadNotice(store, sess.ID, "lead-a")
	leadNotice(store, sess.ID, "lead-a")
	leadNotice(store, sess.ID, "lead-b")
	require.NoError(t, wake(t, a, sess.ID))

	require.Contains(t, logs.String(), "msg=\"Woke with notices\" session_id="+sess.ID+" waking=3 from=\"[lead-a lead-b]\"")
}

func TestALeadAskingInALoopIsHeldPastItsQuestionBudget(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	a := chiefWakeAgent(f.env, &dispatchModel{}, f.store)
	var changed atomic.Int32
	a.onQuestionsChanged = func(context.Context, []int64) { changed.Add(1) }
	askAndWake(t, f, a, maxLeadQuestionWakes)
	before := changed.Load()

	id := f.ask(t, "Again?")
	require.ErrorIs(t, wake(t, a, f.chief.ID), ErrWakeNotAllowed, "a lead re-asking in a loop is stopped")

	q := f.question(t, id)
	require.NotZero(t, q.WakeHeldAt)
	require.Equal(t, session.WakeHeldBudget, q.WakeHeldReason)
	require.Zero(t, q.NotifiedAt)
	require.Equal(t, before+1, changed.Load(), "clients hear the held question")
}

func TestAllLeadsQuestionsAreBoundedTogether(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	a := chiefWakeAgent(f.env, &dispatchModel{}, f.store)
	a.leadWakes.Set(f.chief.ID, map[string]leadWakeCount{"lead-x": {questions: maxChiefQuestionWakes - 1}})

	f.ask(t, "One more?")
	require.NoError(t, wake(t, a, f.chief.ID), "under the session's question bound")
	id := f.ask(t, "And another?")
	require.ErrorIs(t, wake(t, a, f.chief.ID), ErrWakeNotAllowed, "a chief starting a lead per question is stopped")
	require.Equal(t, session.WakeHeldBudget, f.question(t, id).WakeHeldReason)
}

// Not parallel: it captures the default logger.
func TestAHeldWakeNotifiesOnceWhileHeldQuestionsWait(t *testing.T) {
	logs := captureLogs(t)
	f := newLeadQuestionFixture(t)
	a := chiefWakeAgent(f.env, &dispatchModel{}, f.store)
	notices := heldNotices(t, a)
	askAndWake(t, f, a, maxLeadQuestionWakes)

	f.ask(t, "Again?")
	require.ErrorIs(t, wake(t, a, f.chief.ID), ErrWakeNotAllowed)
	select {
	case ev := <-notices:
		require.Equal(t, notify.Notification{
			SessionID: f.chief.ID, SessionTitle: "Chief", Type: notify.TypeWakeHeld, Detail: string(session.WakeHeldBudget),
		}, ev.Payload)
	case <-time.After(5 * time.Second):
		t.Fatal("no notification for the held wake")
	}

	second := f.ask(t, "And again?")
	require.ErrorIs(t, wake(t, a, f.chief.ID), ErrWakeNotAllowed)
	require.Equal(t, session.WakeHeldBudget, f.question(t, second).WakeHeldReason, "the second question is held too")
	require.NotContains(t, logs.String(), "Failed to record a held wake")
	select {
	case ev := <-notices:
		t.Fatalf("a second held question notified again: %+v", ev.Payload)
	default:
	}
}

func TestADraftHoldDoesntNotify(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	notices := broker.Subscribe(t.Context())
	f.c.notify = broker
	id := f.ask(t, "Which branch?")

	f.c.HoldWake(t.Context(), f.chief.ID)

	require.Equal(t, session.WakeHeldDraft, f.question(t, id).WakeHeldReason)
	select {
	case ev := <-notices:
		t.Fatalf("a draft hold notified: %+v", ev.Payload)
	default:
	}
}

func TestAWakeTheEligibilityCheckRefusesRecordsNoHold(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	a := chiefWakeAgent(f.env, &dispatchModel{}, f.store)

	_, err := a.RunWake(dispatchCtx(t), SessionAgentCall{SessionID: f.chief.ID, NonInteractive: true}, func() bool { return false })

	require.ErrorIs(t, err, ErrWakeNotAllowed)
	require.Zero(t, f.question(t, id).WakeHeldAt, "the waker records a draft's hold itself")
}

func TestAWakeWithAQuestionAndAResultChargesBoth(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	a := chiefWakeAgent(f.env, &dispatchModel{}, f.store)
	f.ask(t, "One?")
	f.ask(t, "Two?")
	leadNotice(f.store, f.chief.ID, f.leadID)

	require.NoError(t, wake(t, a, f.chief.ID))

	counts, _ := a.leadWakes.Get(f.chief.ID)
	require.Equal(t, map[string]leadWakeCount{f.leadID: {results: 1, questions: 1}}, counts, "each kind charges once per wake")
}

func TestTheWakeBudgetsAreSizedForRunawayLoopsOnly(t *testing.T) {
	t.Parallel()
	require.Equal(t, 20, maxLeadWakes)
	require.Equal(t, 60, maxChiefWakes)
	require.Equal(t, 30, maxLeadQuestionWakes)
	require.Equal(t, 100, maxChiefQuestionWakes)
}

// Not parallel: it captures the default logger.
func TestAWakeForAShellEventAloneLogsNoNotices(t *testing.T) {
	logs := captureLogs(t)
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, owners := newJobEventsStore()
	owners.set("J01", sess.ID)
	a := chiefWakeAgent(env, &dispatchModel{}, store)
	a.shellWakes = func() bool { return true }

	store.JobCompleted(completedJob("J01", sess.ID), "tail")

	require.NoError(t, wake(t, a, sess.ID))
	require.NotContains(t, logs.String(), "Woke with notices")
}

// wakeNoticeText wakes a's session on one lead notice and returns the
// notice the wake stored.
func wakeNoticeText(t *testing.T, a *sessionAgent, env fakeEnv, store *jobevents.Store) string {
	t.Helper()
	sess, err := env.sessions.Create(t.Context(), "Session", t.TempDir())
	require.NoError(t, err)
	leadNotice(store, sess.ID, "lead-a")
	require.NoError(t, wake(t, a, sess.ID))
	msgs, err := env.messages.ListByType(t.Context(), sess.ID, message.MessageTypeJobEvent)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	return msgs[0].Content().Text
}

func TestAChiefWakeNoticeEndsWithItsWakeRule(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)

	text := wakeNoticeText(t, a, env, store)

	_, tail, _ := strings.Cut(text, "- update from lead-a\n")
	require.Equal(t, jobevents.ChiefWakeClosing+"\n</system_reminder>", tail)
}

func TestOnlyTheChiefsWakeNoticeCarriesTheWakeRule(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	store, _ := newJobEventsStore()
	a := chiefWakeAgent(env, &dispatchModel{}, store)
	a.leadWakeBudget = false
	a.shellWakes = func() bool { return true }

	require.NotContains(t, wakeNoticeText(t, a, env, store), jobevents.ChiefWakeClosing)
}

// chiefNoticesWithAMidRunNotice runs one turn of a chief whose tool queues
// a second lead notice, so it joins the run, and returns the turn's
// notices. With wake, the turn is a wake on a first lead notice; otherwise
// it's the user's prompt.
func chiefNoticesWithAMidRunNotice(t *testing.T, wake bool) []string {
	t.Helper()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	tool := stepTool("work", func(_ context.Context, call int) fantasy.ToolResponse {
		if call == 0 {
			leadNotice(store, sess.ID, "lead-b")
		}
		return fantasy.NewTextResponse("ok")
	})
	m := Model{Model: &scriptedModel{toolName: "work", toolSteps: 1}, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 10000}}
	a := NewSessionAgent(SessionAgentOptions{
		LargeModel: m, SmallModel: m, SystemPrompt: "system", IsYolo: true,
		Sessions: env.sessions, Messages: env.messages, JobEvents: store, Tools: []fantasy.AgentTool{tool},
		ShellWakes: func() bool { return false }, LeadWakeBudget: true,
	})
	if wake {
		leadNotice(store, sess.ID, "lead-a")
		_, err = a.RunWake(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)
	} else {
		_, err = a.Run(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, Prompt: "start", NonInteractive: true})
	}
	require.NoError(t, err)
	msgs, err := env.messages.ListByType(t.Context(), sess.ID, message.MessageTypeJobEvent)
	require.NoError(t, err)
	var texts []string
	for _, msg := range msgs {
		texts = append(texts, msg.Content().Text)
	}
	return texts
}

func TestANoticeJoiningAChiefWakeCarriesTheWakeRule(t *testing.T) {
	t.Parallel()
	texts := chiefNoticesWithAMidRunNotice(t, true)

	require.Len(t, texts, 2)
	for _, text := range texts {
		require.Contains(t, text, jobevents.ChiefWakeClosing)
	}
}

func TestANoticeJoiningTheUsersTurnLeavesOutTheWakeRule(t *testing.T) {
	t.Parallel()
	texts := chiefNoticesWithAMidRunNotice(t, false)

	require.Len(t, texts, 1)
	require.NotContains(t, texts[0], jobevents.ChiefWakeClosing)
}
