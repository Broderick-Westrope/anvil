package agent

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

const childResultMarker = jobevents.ResultsTitle

// finishedBackgroundCall stores a background call of parentID that ended
// with result, and returns its ID.
func finishedBackgroundCall(t *testing.T, env fakeEnv, parentID, id, result string) string {
	t.Helper()
	ctx := t.Context()
	child, err := env.sessions.CreateTaskSession(ctx, id, parentID, "child")
	require.NoError(t, err)
	_, err = env.sessions.CreateSubagent(ctx, session.Subagent{
		SessionID: child.ID, ParentSessionID: parentID, Origin: session.SubagentOriginTask, AgentType: "fixer", Depth: 2,
	})
	require.NoError(t, err)
	require.NoError(t, env.sessions.CreateSubagentCall(ctx, session.SubagentCall{
		ID: id, SessionID: child.ID, Kind: session.SubagentCallNew, Background: true,
		State: session.SubagentCallRunning, InstanceID: "inst", Pid: 1,
	}))
	won, err := env.sessions.EndBackgroundSubagentCall(ctx, id, "inst", session.SubagentCallCompleted, result)
	require.NoError(t, err)
	require.True(t, won)
	return id
}

func childResultNotices(prompt []fantasy.Message) []string {
	var out []string
	for _, msg := range prompt {
		if text := textOf(msg); msg.Role == fantasy.MessageRoleUser && strings.Contains(text, childResultMarker) {
			out = append(out, text)
		}
	}
	return out
}

func TestChildResultIsDeliveredAtTheNextStepOnce(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	callID := finishedBackgroundCall(t, env, sess.ID, "msg-1$$call-1", "- Subagent fixer-1 completed:\n  all done")

	tool := stepTool("work", func(_ context.Context, call int) fantasy.ToolResponse {
		if call == 0 {
			store.AddChildResult(jobevents.ChildResult{CallID: callID, SessionID: sess.ID, Text: "- Subagent fixer-1 completed:\n  all done", Wake: jobevents.WakeCapped})
		}
		return fantasy.NewTextResponse("ok")
	})
	model := &scriptedModel{toolName: "work", toolSteps: 2}
	require.NoError(t, runJobEventsSession(t, jobEventsAgent(env, env.messages, model, store, tool), sess.ID))

	require.Empty(t, childResultNotices(model.prompts[0]))
	got := childResultNotices(model.prompts[1])
	require.Len(t, got, 1)
	require.Contains(t, got[0], "all done")
	require.Len(t, childResultNotices(model.prompts[2]), 1, "the delivered notice stays in history, not repeated")

	call, err := env.sessions.GetSubagentCall(t.Context(), callID)
	require.NoError(t, err)
	require.NotZero(t, call.NotifiedAt)
	require.False(t, store.HasChildResult(callID))
}

func TestChildResultAnotherProcessDeliveredIsDropped(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	callID := finishedBackgroundCall(t, env, sess.ID, "msg-1$$call-1", "result")
	tx, err := env.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = env.sessions.ClaimSubagentNotices(t.Context(), tx, []string{callID}, time.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	store.AddChildResult(jobevents.ChildResult{CallID: callID, SessionID: sess.ID, Text: "result", Wake: jobevents.WakeCapped})
	model := &scriptedModel{toolName: "work", toolSteps: 0}
	require.NoError(t, runJobEventsSession(t, jobEventsAgent(env, env.messages, model, store), sess.ID))

	require.Empty(t, childResultNotices(model.prompts[0]))
	require.False(t, store.HasChildResult(callID))
}

func wakeAgentWith(env fakeEnv, model fantasy.LanguageModel, store *jobevents.Store, shellWakes bool) SessionAgent {
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 10000}}
	return NewSessionAgent(SessionAgentOptions{
		LargeModel: m, SmallModel: m, SystemPrompt: "system", IsYolo: true,
		Sessions: env.sessions, Messages: env.messages, JobEvents: store,
		ShellWakes: func() bool { return shellWakes },
	})
}

func TestFailedChildResultWakesPastTheCapAndACancel(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, owners := newJobEventsStore()
	model := &dispatchModel{}
	a := wakeAgentWith(env, model, store, true)
	ctx := dispatchCtx(t)

	for i := range maxConsecutiveWakes {
		id := fmt.Sprintf("J%02d", i)
		owners.set(id, sess.ID)
		store.JobCompleted(completedJob(id, sess.ID), "")
		_, err := a.RunWake(ctx, SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)
		require.NoError(t, err)
	}
	a.Cancel(sess.ID)

	callID := finishedBackgroundCall(t, env, sess.ID, "msg-1$$call-1", "- Subagent fixer-1 completed:\n  done")
	store.AddChildResult(jobevents.ChildResult{CallID: callID, SessionID: sess.ID, Text: "- Subagent fixer-1 completed:\n  done", Wake: jobevents.WakeCapped})
	res, err := a.RunWake(ctx, SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)
	require.NoError(t, err)
	require.NotNil(t, res)
	prompts, _ := model.snapshot()
	require.Contains(t, textOf(prompts[len(prompts)-1][len(prompts[len(prompts)-1])-1]), "fixer-1 completed")

	owners.set("J10", sess.ID)
	store.JobCompleted(completedJob("J10", sess.ID), "")
	_, err = a.RunWake(ctx, SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)
	require.ErrorIs(t, err, ErrWakeNotAllowed, "the exempt wake didn't reset the cap or the cancel")
}

func TestCancelledChildResultDoesNotWake(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	model := &dispatchModel{}
	a := wakeAgentWith(env, model, store, false)
	ctx := dispatchCtx(t)

	a.Cancel(sess.ID)
	store.AddChildResult(jobevents.ChildResult{CallID: "c1", SessionID: sess.ID, Text: "cancelled", Wake: jobevents.WakeNever})
	_, err = a.RunWake(ctx, SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)
	require.ErrorIs(t, err, ErrWakeNotAllowed)
	require.Zero(t, model.promptCount())
}

func TestShellEventsDoNotWakeWithShellWakesOff(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, owners := newJobEventsStore()
	model := &dispatchModel{}
	a := wakeAgentWith(env, model, store, false)
	owners.set("J01", sess.ID)
	store.JobCompleted(completedJob("J01", sess.ID), "")

	_, err = a.RunWake(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)
	require.ErrorIs(t, err, ErrWakeNotAllowed)
}

func TestExemptWakeThatDeliversNothingRefundsOnlyItsOwnBudget(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, owners := newJobEventsStore()
	model := &dispatchModel{}
	a := wakeAgentWith(env, model, store, true).(*sessionAgent)
	ctx := dispatchCtx(t)
	owners.set("J01", sess.ID)
	store.JobCompleted(completedJob("J01", sess.ID), "")
	_, err = a.RunWake(ctx, SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)
	require.NoError(t, err)
	require.Equal(t, 1, a.wakeCount(sess.ID))

	// Another process already delivered this result, so the wake
	// delivers nothing.
	callID := finishedBackgroundCall(t, env, sess.ID, "msg-1$$call-1", "r")
	tx, err := env.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = env.sessions.ClaimSubagentNotices(t.Context(), tx, []string{callID}, time.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	store.AddChildResult(jobevents.ChildResult{CallID: callID, SessionID: sess.ID, Text: "r", Wake: jobevents.WakeCapped})
	res, err := a.RunWake(ctx, SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)
	require.NoError(t, err)
	require.Nil(t, res)
	require.Equal(t, 1, a.wakeCount(sess.ID), "an exempt wake neither counts toward nor refunds the shell cap")
	exempt, _ := a.exemptWakes.Get(sess.ID)
	require.Zero(t, exempt, "a wake that delivered nothing doesn't use up an exempt wake")
}

// childResultWaker returns a function that queues a finished child
// result for sess, waking by rule, and wakes a.
func childResultWaker(t *testing.T, env fakeEnv, a SessionAgent, store *jobevents.Store, sessID string, rule jobevents.Wake) func(i int) error {
	t.Helper()
	ctx := dispatchCtx(t)
	return func(i int) error {
		id := fmt.Sprintf("msg-%d$$call-%d", i, i)
		finishedBackgroundCall(t, env, sessID, id, "r")
		store.AddChildResult(jobevents.ChildResult{CallID: id, SessionID: sessID, Text: "- Subagent r finished:\n  r", Wake: rule})
		_, err := a.RunWake(ctx, SessionAgentCall{SessionID: sessID, NonInteractive: true}, allowWake)
		return err
	}
}

func TestCompletedChildResultsWakeWithoutLimitUntilACancel(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	model := &dispatchModel{}
	a := wakeAgentWith(env, model, store, false)
	wake := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeFree)

	// An orchestrator's wakes start the next wave of children, so a chain
	// of them runs as long as a foreground turn calling task would.
	many := 3 * (maxExemptWakes + maxConsecutiveWakes)
	for i := range many {
		require.NoError(t, wake(i), "wake %d", i)
	}
	require.Equal(t, many, model.promptCount(), "every result reached the parent")
}

func TestFailedChildResultsWakeOnlyAFewTimes(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := wakeAgentWith(env, &dispatchModel{}, store, false)
	failed := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeCapped)

	// Loop detection works within a turn, not across wakes, so a parent
	// that restarts a child failing the same way would never stop. Past
	// the exempt cap, failed results follow the ordinary cap, not the shell
	// option.
	for i := range maxExemptWakes + maxConsecutiveWakes {
		require.NoError(t, failed(i), "failed wake %d", i)
	}
	require.ErrorIs(t, failed(10), ErrWakeNotAllowed)
	require.NoError(t, childResultWaker(t, env, a, store, sess.ID, jobevents.WakeFree)(11), "a completed result still gets through")
}

func TestACompletedResultRefillsTheFailedResultBudget(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := wakeAgentWith(env, &dispatchModel{}, store, false)
	failed := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeCapped)
	completed := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeFree)

	// A long orchestration sees the odd failure; only a run of them stops
	// it.
	for round := range 4 {
		for i := range maxExemptWakes + maxConsecutiveWakes - 1 {
			require.NoError(t, failed(round*100+i), "round %d failed wake %d", round, i)
		}
		require.NoError(t, completed(round*100+50), "round %d", round)
	}
}

func TestChildResultsWakeAFewTimesAfterACancel(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := wakeAgentWith(env, &dispatchModel{}, store, false)
	wake := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeFree)

	for i := range maxExemptWakes + 1 {
		require.NoError(t, wake(i), "wakes before the cancel don't count")
	}
	a.Cancel(sess.ID)
	for i := range maxExemptWakes {
		require.NoError(t, wake(10+i), "exempt wake %d after the cancel", i)
	}
	require.ErrorIs(t, wake(20), ErrWakeNotAllowed, "Esc stops a parent that keeps starting children")

	_, err = a.Run(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, Prompt: "hi", NonInteractive: true})
	require.NoError(t, err)
	require.NoError(t, wake(21), "user input lifts the cancel")
}

func TestACompletedResultDeliveredMidTurnRefillsTheBudgets(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	// The first wake's turn takes a tool step, during which a sibling
	// completes, so its result arrives at the next step, not by a wake.
	completedID := finishedBackgroundCall(t, env, sess.ID, "msg-c$$call-c", "r")
	tool := stepTool("work", func(_ context.Context, call int) fantasy.ToolResponse {
		if call == 0 {
			store.AddChildResult(jobevents.ChildResult{CallID: completedID, SessionID: sess.ID, Text: "- Subagent c completed:\n  r", Wake: jobevents.WakeFree})
		}
		return fantasy.NewTextResponse("ok")
	})
	a := jobEventsAgent(env, env.messages, &scriptedModel{toolName: "work", toolSteps: 1}, store, tool)
	failed := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeCapped)

	require.NoError(t, failed(0))
	require.False(t, store.HasChildResult(completedID), "the completed result was delivered mid-turn")
	for i := range maxExemptWakes + maxConsecutiveWakes {
		require.NoError(t, failed(1+i), "failed wake %d after the refill", i)
	}
	require.ErrorIs(t, failed(99), ErrWakeNotAllowed)
}

func TestFailuresBeforeACancelLeaveTheWholeGraceAfterIt(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := wakeAgentWith(env, &dispatchModel{}, store, false)
	failed := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeCapped)
	completed := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeFree)

	for i := range maxExemptWakes {
		require.NoError(t, failed(i))
	}
	a.Cancel(sess.ID)
	for i := range maxExemptWakes {
		require.NoError(t, completed(10+i), "grace wake %d after the cancel", i)
	}
	require.ErrorIs(t, completed(20), ErrWakeNotAllowed)
}

func TestAnotherCancelDoesNotRefillTheWakesAfterACancel(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := wakeAgentWith(env, &dispatchModel{}, store, false)
	wake := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeFree)

	for i := range maxExemptWakes {
		a.Cancel(sess.ID)
		require.NoError(t, wake(i), "exempt wake %d", i)
	}
	a.Cancel(sess.ID)
	require.ErrorIs(t, wake(10), ErrWakeNotAllowed, "pressing Esc on each woken turn stops the parent")
}

func TestExemptWakeCapMatchesTheShellCap(t *testing.T) {
	t.Parallel()
	require.Equal(t, maxConsecutiveWakes, maxExemptWakes, "Esc stops a parent that keeps starting children after this many wakes")
}

func TestARefusedWakeWithAResultWaitingIsLogged(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	a := wakeAgentWith(env, &dispatchModel{}, store, false)
	failed := childResultWaker(t, env, a, store, sess.ID, jobevents.WakeCapped)
	for i := range maxExemptWakes + maxConsecutiveWakes {
		require.NoError(t, failed(i))
	}
	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })

	require.ErrorIs(t, failed(99), ErrWakeNotAllowed)
	require.Contains(t, logs.String(), "session_id="+sess.ID)
	require.Contains(t, logs.String(), "background result")
}

func TestACompactionContinuationIsUserInputOnlyAfterTheUsersPrompt(t *testing.T) {
	t.Parallel()
	harness := []message.InjectionContent{{Text: "continue", Source: message.InjectionSourceHarness}}
	tests := map[string]struct {
		call     SessionAgentCall
		userTurn bool
	}{
		"the user's prompt": {call: SessionAgentCall{Prompt: "fix it"}, userTurn: true},
		"a wake":            {call: SessionAgentCall{wake: true}},
		"a resumed run":     {call: SessionAgentCall{Prompt: "fix it", Injections: harness}},
		"a continuation's":  {call: SessionAgentCall{harnessPrompt: true, Prompt: "continue"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
			require.NoError(t, err)
			store, _ := newJobEventsStore()
			a := wakeAgentWith(env, &dispatchModel{}, store, false).(*sessionAgent)
			a.Cancel(sess.ID)

			call := tc.call
			call.SessionID, call.NonInteractive = sess.ID, true
			_, err = a.continuation(continuationOf(call)).run(dispatchCtx(t))
			require.NoError(t, err)

			suppressed, _ := a.wakeSuppressed.Get(sess.ID)
			require.Equal(t, !tc.userTurn, suppressed, "only the user's input lifts a cancel")
		})
	}
}

func TestAResumedContinuationIsStillNotUserInput(t *testing.T) {
	t.Parallel()
	resumed := withNext(SessionAgentCall{SessionID: "s"}, SessionAgentCall{harnessPrompt: true, Prompt: "continue"})
	require.False(t, userTurn(resumed), "a resume would lift the cancel")
}
