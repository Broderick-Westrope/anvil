package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

// queueFixture runs a blocking first turn on session "s" so prompts queue
// behind it, and records the order queued work runs in.
type queueFixture struct {
	a       *admission
	release chan struct{}
	done    chan error
	mu      sync.Mutex
	order   []string
}

func newQueueFixture(t *testing.T) *queueFixture {
	t.Helper()
	f := &queueFixture{a: newAdmission(t.Context()), release: make(chan struct{}), done: make(chan error, 1)}
	entered := make(chan struct{})
	go func() {
		_, err := f.a.submit(t.Context(), "s", userJob("running", blockingRun("running", entered, f.release)))
		f.done <- err
	}()
	<-entered
	return f
}

func userJob(text string, run func(context.Context) (*fantasy.AgentResult, error)) submission {
	return submission{prompt: text, input: QueuedInput{Text: text}, run: run}
}

func (f *queueFixture) record(name string) func(context.Context) (*fantasy.AgentResult, error) {
	return func(context.Context) (*fantasy.AgentResult, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.order = append(f.order, name)
		return nil, nil
	}
}

func (f *queueFixture) queue(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		_, err := f.a.submit(t.Context(), "s", userJob(text, f.record(text)))
		require.NoError(t, err)
	}
}

func (f *queueFixture) ran() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.order...)
}

// finish lets the running turn end and waits until the session is idle.
func (f *queueFixture) finish(t *testing.T) {
	t.Helper()
	close(f.release)
	<-f.done
	require.Eventually(t, func() bool { return !f.a.busy("s") }, time.Second, time.Millisecond)
}

func itemTexts(items []QueuedItem) []string {
	var texts []string
	for _, item := range items {
		texts = append(texts, item.Input.Text)
	}
	return texts
}

func itemID(t *testing.T, a *admission, text string) string {
	t.Helper()
	for _, item := range a.queuedItems("s") {
		if item.Input.Text == text {
			return item.ID
		}
	}
	t.Fatalf("%q isn't queued", text)
	return ""
}

func TestQueuedItemsListTheUsersPromptsInOrderWithStableIDs(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two", "three")
	items := f.a.queuedItems("s")
	require.Equal(t, []string{"one", "two", "three"}, itemTexts(items))
	require.NotEqual(t, items[0].ID, items[1].ID)
	require.Equal(t, items, f.a.queuedItems("s"))
	f.finish(t)
}

func TestRemovingAQueuedItemLeavesTheRestToRunInOrder(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two", "three")
	input, err := f.a.removeQueued("s", itemID(t, f.a, "two"))
	require.NoError(t, err)
	require.Equal(t, "two", input.Text)
	require.Equal(t, []string{"one", "three"}, itemTexts(f.a.queuedItems("s")))
	f.finish(t)
	require.Equal(t, []string{"one", "three"}, f.ran())
}

func TestMovingAnItemUpRunsItEarlierAndLeavesHiddenWorkInPlace(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two")
	silent := make(chan error, 1)
	go func() {
		_, err := f.a.submitAwait(t.Context(), "s", submission{silent: true, run: f.record("meta")})
		silent <- err
	}()
	require.Eventually(t, func() bool { return queueLen(f.a, "s") == 3 }, time.Second, time.Millisecond)
	f.queue(t, "three")

	id := itemID(t, f.a, "three")
	require.NoError(t, f.a.moveQueued("s", id, -1))
	require.NoError(t, f.a.moveQueued("s", id, -1))
	require.Equal(t, []string{"three", "one", "two"}, itemTexts(f.a.queuedItems("s")))
	require.NoError(t, f.a.moveQueued("s", id, -1), "already first")
	require.Equal(t, []string{"three", "one", "two"}, itemTexts(f.a.queuedItems("s")))

	f.finish(t)
	require.NoError(t, <-silent)
	require.Equal(t, []string{"three", "one", "meta", "two"}, f.ran())
}

func TestActingOnAnItemThatIsNoLongerQueuedChangesNothing(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	id := itemID(t, f.a, "one")
	f.finish(t)
	require.Equal(t, []string{"one"}, f.ran())

	_, err := f.a.removeQueued("s", id)
	require.ErrorIs(t, err, ErrNotQueued)
	_, err = f.a.editQueued("s", id)
	require.ErrorIs(t, err, ErrNotQueued)
	require.ErrorIs(t, f.a.moveQueued("s", id, 1), ErrNotQueued)
	require.False(t, f.a.paused("s"), "a refused edit doesn't pause")
}

func TestAnOpenDialogHoldsTheQueueUntilItCloses(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two")
	f.a.setDialogOpen("s", true)
	f.finish(t)
	require.Empty(t, f.ran())

	release := f.a.reserve([]string{"s"})
	release()
	require.Empty(t, f.ran(), "releasing a branch summary's hold doesn't start it")

	f.a.setDialogOpen("s", false)
	require.Eventually(t, func() bool { return len(f.ran()) == 2 }, time.Second, time.Millisecond)
	require.Equal(t, []string{"one", "two"}, f.ran())
}

func TestPausingKeepsTheQueueOnAnIdleSessionUntilResumed(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two")
	f.a.setPaused("s", true)
	f.finish(t)
	require.Empty(t, f.ran())
	require.True(t, f.a.paused("s"))
	require.Equal(t, []string{"one", "two"}, itemTexts(f.a.queuedItems("s")))

	f.a.setPaused("s", false)
	require.Eventually(t, func() bool { return len(f.ran()) == 2 }, time.Second, time.Millisecond)
	require.False(t, f.a.paused("s"))
}

// A pause only holds while there is something to protect: a user pause
// stays through an edit of the last prompt, and lifts when the edit is
// discarded with nothing queued.
func TestAUserPauseLastsAsLongAsAnEditOfTheLastPrompt(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	require.True(t, f.a.paused("s"))
	f.a.endEdit("s")
	require.False(t, f.a.paused("s"))
	f.finish(t)
}

func TestPausingWithNothingQueuedDoesNothing(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.a.setPaused("s", true)
	require.False(t, f.a.paused("s"))
	f.queue(t, "one")
	f.finish(t)
	require.Eventually(t, func() bool { return len(f.ran()) == 1 }, time.Second, time.Millisecond)
}

func TestDeletingTheLastQueuedItemClearsThePause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	_, err := f.a.removeQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	require.False(t, f.a.paused("s"))

	f.queue(t, "two")
	f.finish(t)
	require.Eventually(t, func() bool { return len(f.ran()) == 1 }, time.Second, time.Millisecond)
	require.Equal(t, []string{"two"}, f.ran())
}

func TestAnEditedLastPromptSentWhileBusyWaitsPausedUntilResumed(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	input, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	require.True(t, f.a.paused("s"))

	f.queue(t, input.Text+" fixed")
	f.a.endEdit("s")
	require.True(t, f.a.paused("s"), "a prompt is queued, so the edit's pause stays")
	f.finish(t)
	require.Empty(t, f.ran())

	f.a.setPaused("s", false)
	require.Eventually(t, func() bool { return len(f.ran()) == 1 }, time.Second, time.Millisecond)
	require.Equal(t, []string{"one fixed"}, f.ran())
}

func TestADiscardedEditOfTheLastPromptClearsThePause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	f.a.endEdit("s")
	require.False(t, f.a.paused("s"))

	f.queue(t, "two")
	f.finish(t)
	require.Eventually(t, func() bool { return len(f.ran()) == 1 }, time.Second, time.Millisecond)
}

func TestSendingOnAnIdlePausedSessionRunsTheNewPromptAndKeepsTheQueue(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.finish(t)

	_, err := f.a.submit(t.Context(), "s", userJob("now", f.record("now")))
	require.NoError(t, err)
	require.Equal(t, []string{"now"}, f.ran())
	require.Equal(t, []string{"one"}, itemTexts(f.a.queuedItems("s")))
	require.True(t, f.a.paused("s"))
}

func TestAFailedTurnPausesThePromptsQueuedBehindIt(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	entered, release := make(chan struct{}), make(chan struct{})
	failed := make(chan struct{})
	go func() {
		defer close(failed)
		_, _ = a.submit(t.Context(), "s", userJob("A", func(ctx context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			<-release
			return nil, errors.New("provider error")
		}))
	}()
	<-entered
	var ran []string
	var mu sync.Mutex
	rec := func(name string) func(context.Context) (*fantasy.AgentResult, error) {
		return func(context.Context) (*fantasy.AgentResult, error) {
			mu.Lock()
			defer mu.Unlock()
			ran = append(ran, name)
			return nil, nil
		}
	}
	for _, text := range []string{"one", "two"} {
		_, err := a.submit(t.Context(), "s", userJob(text, rec(text)))
		require.NoError(t, err)
	}
	close(release)
	<-failed
	require.Eventually(t, func() bool { return !a.busy("s") }, time.Second, time.Millisecond)
	require.True(t, a.paused("s"))

	_, err := a.submit(t.Context(), "s", userJob("retry", rec("retry")))
	require.NoError(t, err)
	require.Equal(t, []string{"retry"}, ran)
	require.Equal(t, []string{"one", "two"}, itemTexts(a.queuedItems("s")))
	require.True(t, a.paused("s"))
}

func TestATurnThatFailsWhileTheDialogIsOpenLeavesTheQueuePaused(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	entered, release := make(chan struct{}), make(chan struct{})
	failed := make(chan struct{})
	go func() {
		defer close(failed)
		_, _ = a.submit(t.Context(), "s", userJob("A", func(ctx context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			<-release
			return nil, errors.New("provider error")
		}))
	}()
	<-entered
	_, err := a.submit(t.Context(), "s", userJob("one", instantRun("one")))
	require.NoError(t, err)
	a.setDialogOpen("s", true)
	close(release)
	<-failed
	a.setDialogOpen("s", false)
	require.True(t, a.paused("s"))
	require.Equal(t, []string{"one"}, itemTexts(a.queuedItems("s")))
}

func TestATurnThatFailsDuringSetupDoesntPauseTheQueue(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	ran := make(chan struct{})
	_, err := a.submit(t.Context(), "s", userJob("A", func(ctx context.Context) (*fantasy.AgentResult, error) {
		_, err := a.submit(t.Context(), "s", userJob("one", func(context.Context) (*fantasy.AgentResult, error) {
			close(ran)
			return nil, nil
		}))
		require.NoError(t, err)
		ctx.Value(ownerKey{}).(*submissionOwner).handoffOnError = true
		return nil, errors.New("setup failed")
	}))
	require.Error(t, err)
	<-ran
	require.False(t, a.paused("s"))
}

func TestAFailedWakeDoesntPauseTheQueue(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	owner, err := a.claimIdle(t.Context(), "s", func() error { return nil })
	require.NoError(t, err)
	ran := make(chan struct{})
	_, err = a.execute(owner, submission{wake: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
		_, err := a.submit(t.Context(), "s", userJob("one", func(context.Context) (*fantasy.AgentResult, error) {
			close(ran)
			return nil, nil
		}))
		require.NoError(t, err)
		return nil, errors.New("wake failed")
	}})
	require.Error(t, err)
	<-ran
	require.False(t, a.paused("s"))
}

func TestContinuationsAndWakesRunWhileThePauseHoldsAndStayHidden(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.a.mu.Lock()
	f.a.queues["s"] = append(f.a.queues["s"], submission{prompt: "resume", continuation: true, run: f.record("resume")})
	f.a.mu.Unlock()
	require.Equal(t, []string{"one"}, itemTexts(f.a.queuedItems("s")))

	f.finish(t)
	require.Equal(t, []string{"resume"}, f.ran())
	require.True(t, f.a.paused("s"))

	owner, err := f.a.claimIdle(t.Context(), "s", func() error { return nil })
	require.NoError(t, err)
	_, err = f.a.execute(owner, submission{wake: true, run: f.record("wake")})
	require.NoError(t, err)
	require.Equal(t, []string{"resume", "wake"}, f.ran())
	require.True(t, f.a.paused("s"))
}

func TestClearKeepsAContinuationAndCancelDropsIt(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		stop       func(a *admission)
		wantLeft   []string
		wantPaused bool
	}{
		"clear":  {stop: func(a *admission) { a.clear("s") }, wantLeft: []string{"resume"}},
		"cancel": {stop: func(a *admission) { a.cancel("s") }, wantLeft: []string{"one"}, wantPaused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newAdmission(t.Context())
			a.queues["s"] = []submission{
				{prompt: "resume", continuation: true},
				{prompt: "one", input: QueuedInput{Text: "one"}},
			}
			tc.stop(a)
			var left []string
			for _, job := range a.queues["s"] {
				left = append(left, job.prompt)
			}
			require.Equal(t, tc.wantLeft, left)
			require.Equal(t, tc.wantPaused, a.paused("s"))
		})
	}
}

func TestCancellingKeepsTheQueuePausedAndRunsAPromptSentWhileItUnwinds(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two")
	f.a.cancel("s")
	require.True(t, f.a.paused("s"))
	f.queue(t, "instead")
	<-f.done
	require.Eventually(t, func() bool { return len(f.ran()) == 1 }, time.Second, time.Millisecond)
	require.Equal(t, []string{"instead"}, f.ran())
	require.Equal(t, []string{"one", "two"}, itemTexts(f.a.queuedItems("s")))
	require.True(t, f.a.paused("s"))
}

func TestClearingTheQueueLiftsThePause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.a.clear("s")
	require.False(t, f.a.paused("s"))
	require.Empty(t, f.a.queuedItems("s"))
	f.finish(t)
}

func TestAnExclusiveJobRunsPastAPausedQueue(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.finish(t)
	_, err := f.a.submit(t.Context(), "s", submission{exclusive: true, run: f.record("compact")})
	require.NoError(t, err)
	require.Equal(t, []string{"compact"}, f.ran())
}

func TestQueuedTotalCountsUserPromptsAcrossSessions(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	a.queues["s"] = []submission{{prompt: "one"}, {silent: true}}
	a.queues["t"] = []submission{{prompt: "two"}, {prompt: "resume", continuation: true}}
	require.Equal(t, 2, a.queuedTotal())
}

func TestSendingAnEditedPromptWhileBusyKeepsTheEditsPause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	job := userJob("one fixed", f.record("one fixed"))
	job.input.EndsEdit = true
	_, err = f.a.submit(t.Context(), "s", job)
	require.NoError(t, err)
	require.True(t, f.a.paused("s"))
	f.finish(t)
	require.Empty(t, f.ran())
}

func TestSendingAnEditedPromptOnAnIdleSessionLiftsTheEditsPause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	f.finish(t)

	job := userJob("one fixed", f.record("one fixed"))
	job.input.EndsEdit = true
	_, err = f.a.submit(t.Context(), "s", job)
	require.NoError(t, err)
	require.Equal(t, []string{"one fixed"}, f.ran())
	require.False(t, f.a.paused("s"))
}

func TestAPromptSentAfterCancellingRunsOnceTheTurnUnwinds(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	entered, unwind := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = a.submit(t.Context(), "s", userJob("A", func(ctx context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			<-ctx.Done()
			<-unwind
			return nil, ctx.Err()
		}))
	}()
	<-entered
	a.cancel("s")
	ran := make(chan struct{})
	_, err := a.submit(t.Context(), "s", userJob("instead", func(context.Context) (*fantasy.AgentResult, error) {
		close(ran)
		return nil, nil
	}))
	require.NoError(t, err)
	close(unwind)
	<-done
	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("the prompt sent after the cancel was paused")
	}
	require.False(t, a.paused("s"))
}

func TestPausedPromptsLeaveTheOwnerWithNothingWaiting(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	owner := a.claim(t.Context(), "s")
	a.enqueue("s", userJob("one", nil))
	require.False(t, a.ownsWithNothingWaiting(owner.ctx, "s"))
	a.pause("s")
	require.True(t, a.ownsWithNothingWaiting(owner.ctx, "s"))
}

func TestAFailureOfAPromptStartedByResumingIsReported(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	type report struct {
		id  string
		err error
	}
	reported := make(chan report, 1)
	f.a.onUnwatchedError = func(id string, err error) { reported <- report{id, err} }
	failure := errors.New("mcp init failed")
	_, err := f.a.submit(t.Context(), "s", userJob("one", func(context.Context) (*fantasy.AgentResult, error) { return nil, failure }))
	require.NoError(t, err)
	f.a.setPaused("s", true)
	f.finish(t)

	f.a.setPaused("s", false)
	select {
	case got := <-reported:
		require.Equal(t, "s", got.id)
		require.ErrorIs(t, got.err, failure)
	case <-time.After(time.Second):
		t.Fatal("the failure was never reported")
	}
}

func TestAFailedContinuationOfTheUsersTurnPausesTheQueue(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	resuming, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = a.submit(t.Context(), "s", userJob("A", func(ctx context.Context) (*fantasy.AgentResult, error) {
			a.continueWith(ctx, "s", submission{prompt: "resume", run: func(context.Context) (*fantasy.AgentResult, error) {
				close(resuming)
				<-release
				return nil, errors.New("provider error")
			}})
			return nil, nil
		}))
	}()
	<-resuming
	_, err := a.submit(t.Context(), "s", userJob("one", instantRun("one")))
	require.NoError(t, err)
	close(release)
	<-done
	require.True(t, a.paused("s"))
	require.Equal(t, []string{"one"}, itemTexts(a.queuedItems("s")))
}

func TestASendDuringABranchSummaryHoldRunsPastThePauseOnRelease(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.finish(t)

	release := f.a.reserve([]string{"s"})
	_, err := f.a.submit(t.Context(), "s", userJob("now", f.record("now")))
	require.NoError(t, err)
	release()
	require.Eventually(t, func() bool { return len(f.ran()) == 1 }, time.Second, time.Millisecond)
	require.Equal(t, []string{"now"}, f.ran())
	require.Equal(t, []string{"one"}, itemTexts(f.a.queuedItems("s")))
}

func TestDeletingTheLastOtherItemDuringAnEditKeepsTheEditsPause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two")
	_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	_, err = f.a.removeQueued("s", itemID(t, f.a, "two"))
	require.NoError(t, err)
	require.True(t, f.a.paused("s"))
	f.a.endEdit("s")
	require.False(t, f.a.paused("s"))
	f.finish(t)
}

func TestAnIdleSendHeldByTheDialogRunsPastThePauseWhenItCloses(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.finish(t)
	f.a.setDialogOpen("s", true)
	_, err := f.a.submit(t.Context(), "s", userJob("now", f.record("now")))
	require.NoError(t, err)
	require.Empty(t, f.ran())
	f.a.setDialogOpen("s", false)
	require.Eventually(t, func() bool { return len(f.ran()) == 1 }, time.Second, time.Millisecond)
	require.Equal(t, []string{"now"}, f.ran())
}

func TestAnExplicitPauseHoldsAnEarlierHeldIdleSend(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.finish(t)
	release := f.a.reserve([]string{"s"})
	_, err := f.a.submit(t.Context(), "s", userJob("now", f.record("now")))
	require.NoError(t, err)
	f.a.setPaused("s", true)
	release()
	require.Never(t, func() bool { return len(f.ran()) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
}

func TestAnEndedEditsPauseLiftsWhenTheQueueEmpties(t *testing.T) {
	t.Parallel()

	for name, empty := range map[string]func(f *queueFixture){
		"delete": func(f *queueFixture) {
			for _, item := range f.a.queuedItems("s") {
				_, err := f.a.removeQueued("s", item.ID)
				require.NoError(t, err)
			}
		},
		"esc clear": func(f *queueFixture) { f.a.clear("s") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newQueueFixture(t)
			f.queue(t, "one", "two")
			_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
			require.NoError(t, err)
			job := userJob("one fixed", f.record("one fixed"))
			job.input.EndsEdit = true
			_, err = f.a.submit(t.Context(), "s", job)
			require.NoError(t, err)
			require.True(t, f.a.paused("s"))

			empty(f)
			require.False(t, f.a.paused("s"))
			f.queue(t, "three")
			f.finish(t)
			require.Equal(t, []string{"three"}, f.ran())
		})
	}
}

func TestAFailurePauseStaysWhileAnEditIsOpen(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two")
	f.a.mu.Lock()
	f.a.pause("s")
	f.a.mu.Unlock()
	_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	_, err = f.a.removeQueued("s", itemID(t, f.a, "two"))
	require.NoError(t, err)
	require.True(t, f.a.paused("s"), "the edited prompt is still to come")
	f.a.endEdit("s")
	require.False(t, f.a.paused("s"))
	f.finish(t)
}

func TestAnEditsPauseLiftsOnceTheEditedPromptHasRunPastAHold(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	f.finish(t)
	release := f.a.reserve([]string{"s"})
	job := userJob("one fixed", f.record("one fixed"))
	job.input.EndsEdit = true
	_, err = f.a.submit(t.Context(), "s", job)
	require.NoError(t, err)
	release()
	require.Eventually(t, func() bool { return len(f.ran()) == 1 }, time.Second, time.Millisecond)
	require.Eventually(t, func() bool { return !f.a.busy("s") }, time.Second, time.Millisecond)
	require.False(t, f.a.paused("s"), "nothing is queued and no edit is open")

	release2, done := make(chan struct{}), make(chan struct{})
	entered := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.a.submit(t.Context(), "s", userJob("busy", blockingRun("busy", entered, release2)))
	}()
	<-entered
	f.queue(t, "two")
	close(release2)
	<-done
	require.Eventually(t, func() bool { return len(f.ran()) == 2 }, time.Second, time.Millisecond,
		"the edit's old pause doesn't come back for the next prompt")
}

func TestANewPauseHoldsPromptsSentPastAnEarlierOne(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	entered, unwind, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = a.submit(t.Context(), "s", userJob("A", func(ctx context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			<-unwind // Ignores the cancel until released, so B and C queue behind it.
			return nil, context.Canceled
		}))
	}()
	<-entered
	a.cancel("s")
	var ran atomic.Bool
	_, err := a.submit(t.Context(), "s", userJob("B", func(context.Context) (*fantasy.AgentResult, error) {
		return nil, errors.New("provider error")
	}))
	require.NoError(t, err)
	_, err = a.submit(t.Context(), "s", userJob("C", func(context.Context) (*fantasy.AgentResult, error) {
		ran.Store(true)
		return nil, nil
	}))
	require.NoError(t, err)
	close(unwind)
	<-done
	require.Eventually(t, func() bool { return !a.busy("s") }, time.Second, time.Millisecond)
	require.False(t, ran.Load(), "B failed, so C waits")
	require.Equal(t, []string{"C"}, queuedTexts(a, "s"))
	require.True(t, a.paused("s"))
}

func TestForgettingASessionDropsItsQueueAndPause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.finish(t)
	f.a.forget("s")
	require.Zero(t, f.a.queuedTotal())
	require.False(t, f.a.paused("s"))
}

// queuedTexts lists the text of the user's prompts queued on id.
func queuedTexts(a *admission, id string) []string {
	return itemTexts(a.queuedItems(id))
}

// Queue operations racing the runs they hold must neither deadlock nor
// leave the session busy; run with -race.
func TestQueueOperationsRaceRunsSafely(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 25 {
				_, _ = a.submit(t.Context(), "s", userJob(fmt.Sprint(i, j), instantRun("ok")))
				switch j % 6 {
				case 0:
					a.setPaused("s", j%4 == 0)
				case 1:
					a.setDialogOpen("s", j%4 == 1)
				case 2:
					if items := a.queuedItems("s"); len(items) > 0 {
						if _, err := a.editQueued("s", items[0].ID); err == nil {
							a.endEdit("s")
						}
					}
				case 3:
					a.cancel("s")
				case 4:
					a.clear("s")
				}
			}
		})
	}
	wg.Wait()
	a.setDialogOpen("s", false)
	a.setPaused("s", false)
	a.clear("s")
	require.Eventually(t, func() bool { return !a.busy("s") }, 5*time.Second, time.Millisecond)
	a.mu.Lock()
	defer a.mu.Unlock()
	require.Empty(t, a.userQueues, "no pause, edit or dialog hold is left behind")
	require.Empty(t, a.queues)
}

func TestAFailedUserPromptChainedBehindSilentWorkIsReported(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	reported := make(chan error, 2)
	a.onUnwatchedError = func(_ string, err error) { reported <- err }
	release := a.reserve([]string{"s"})
	silent := make(chan error, 1)
	go func() {
		_, err := a.submitAwait(t.Context(), "s", submission{silent: true, run: instantRun("meta")})
		silent <- err
	}()
	require.Eventually(t, func() bool { return queueLen(a, "s") == 1 }, time.Second, time.Millisecond)
	failure := errors.New("provider error")
	a.mu.Lock()
	a.enqueue("s", userJob("one", func(context.Context) (*fantasy.AgentResult, error) { return nil, failure }))
	a.mu.Unlock()
	release()
	require.NoError(t, <-silent)
	select {
	case err := <-reported:
		require.ErrorIs(t, err, failure)
	case <-time.After(time.Second):
		t.Fatal("the chained prompt's failure was never reported")
	}
}

func TestAFailedSilentJobChainedBehindAPromptIsNotReported(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	reported := make(chan error, 2)
	f.a.onUnwatchedError = func(_ string, err error) { reported <- err }
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.finish(t)
	f.a.mu.Lock()
	f.a.queues["s"] = append(f.a.queues["s"], submission{silent: true, run: func(context.Context) (*fantasy.AgentResult, error) {
		return nil, errors.New("disk full")
	}})
	f.a.mu.Unlock()
	f.a.setPaused("s", false)
	require.Eventually(t, func() bool { return queueLen(f.a, "s") == 0 && !f.a.busy("s") }, time.Second, time.Millisecond)
	require.Never(t, func() bool { return len(reported) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
}

func TestExclusiveWorkIsNeverTheUsersPrompt(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	a.setDialogOpen("s", true)
	ran := false
	_, err := a.submit(t.Context(), "s", submission{exclusive: true, run: func(context.Context) (*fantasy.AgentResult, error) {
		ran = true
		return nil, nil
	}})
	require.NoError(t, err)
	require.True(t, ran, "compaction runs with the dialog open")
	require.Empty(t, a.queuedItems("s"))
}

func TestAnIdleSendWithTheDialogOpenOnAnEmptyQueueRuns(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	a.setDialogOpen("s", true)
	ran := false
	_, err := a.submit(t.Context(), "s", userJob("now", func(context.Context) (*fantasy.AgentResult, error) {
		ran = true
		return nil, nil
	}))
	require.NoError(t, err)
	require.True(t, ran)
}

func TestQueuedItemsBySessionListsEveryUserPrompt(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	a.queues["s"] = []submission{{prompt: "one", input: QueuedInput{Text: "one"}, id: "q1"}, {silent: true}}
	a.queues["t"] = []submission{{prompt: "resume", continuation: true}}
	a.queues["u"] = []submission{{prompt: "two", input: QueuedInput{Text: "two"}, id: "q2"}}
	require.Equal(t, map[string][]QueuedItem{
		"s": {{ID: "q1", Input: QueuedInput{Text: "one"}}},
		"u": {{ID: "q2", Input: QueuedInput{Text: "two"}}},
	}, a.queuedItemsBySession())
}

// A continuation registered from outside the session's run queues without
// starting, so the next send on the idle session finds it waiting.
func TestASendOnAnIdleSessionRunsWorkLeftQueuedBeforeIt(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.finish(t)
	f.a.continueWith(t.Context(), "s", submission{prompt: "resume", run: f.record("resume")})
	require.Equal(t, 1, queueLen(f.a, "s"))

	_, err := f.a.submit(t.Context(), "s", userJob("now", f.record("now")))
	require.NoError(t, err)
	require.Equal(t, []string{"resume", "now"}, f.ran())
	require.Zero(t, queueLen(f.a, "s"))
}

// An idle send that queues behind work left on the session still runs
// past the pause, like any idle send.
func TestASendOnAnIdlePausedSessionWithWorkLeftQueuedRunsAfterIt(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	f.finish(t)
	f.a.continueWith(t.Context(), "s", submission{prompt: "resume", run: f.record("resume")})

	_, err := f.a.submit(t.Context(), "s", userJob("now", f.record("now")))
	require.NoError(t, err)
	require.Equal(t, []string{"resume", "now"}, f.ran())
	require.Equal(t, []string{"one"}, queuedTexts(f.a, "s"))
	require.True(t, f.a.paused("s"))
}

func TestQueuedPromptsGetIDsInTheOrderTheyQueue(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two")
	items := f.a.queuedItems("s")
	require.Equal(t, []string{"q1", "q2"}, []string{items[0].ID, items[1].ID})
	f.finish(t)
}

func TestASendWhileBusyAndHeldWaitsBehindThePause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setPaused("s", true)
	release := f.a.reserve([]string{"s"})
	f.queue(t, "now")
	release()
	f.finish(t)
	require.Empty(t, f.ran())
	require.Equal(t, []string{"one", "now"}, queuedTexts(f.a, "s"))
}

func TestReleasingAHoldOnSeveralSessionsStartsWorkOnTheIdleOnes(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	entered, unblock, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = a.submit(t.Context(), "busy", userJob("running", blockingRun("running", entered, unblock)))
	}()
	<-entered
	release := a.reserve([]string{"busy", "idle"})
	ran := make(chan struct{})
	_, err := a.submit(t.Context(), "idle", userJob("one", func(context.Context) (*fantasy.AgentResult, error) {
		close(ran)
		return nil, nil
	}))
	require.NoError(t, err)

	release()
	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("the idle session's prompt never started")
	}
	close(unblock)
	<-done
}

func TestAQueuedPromptHandsBackWhatTheUserSubmitted(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		input QueuedInput
		want  QueuedInput
	}{
		"typed text":         {input: QueuedInput{Text: "/review"}, want: QueuedInput{Text: "/review"}},
		"no input":           {want: QueuedInput{Text: "rendered"}},
		"only an attachment": {input: QueuedInput{Attachments: []message.Attachment{{FileName: "a.txt"}}}, want: QueuedInput{Attachments: []message.Attachment{{FileName: "a.txt"}}}},
		"only a skill":       {input: QueuedInput{Skills: []string{"go-style"}}, want: QueuedInput{Skills: []string{"go-style"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newAdmission(t.Context())
			a.mu.Lock()
			a.enqueue("s", submission{prompt: "rendered", input: tc.input})
			a.mu.Unlock()
			items := a.queuedItems("s")
			require.Len(t, items, 1)
			require.Equal(t, tc.want, items[0].Input)
		})
	}
}

func TestMovingTheLastItemDownChangesNothing(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one", "two")
	require.NoError(t, f.a.moveQueued("s", itemID(t, f.a, "two"), 1))
	require.Equal(t, []string{"one", "two"}, queuedTexts(f.a, "s"))
	f.finish(t)
}

func TestEndingAnEditOnASessionWithNoQueueStateKeepsNone(t *testing.T) {
	t.Parallel()

	a := newAdmission(t.Context())
	a.endEdit("s")
	a.mu.Lock()
	defer a.mu.Unlock()
	require.Empty(t, a.userQueues)
}

// An edit's end with no edit open, such as a refused send's, mustn't count
// against the next edit and lift its pause early.
func TestAStrayEndEditDoesntLiftTheNextEditsPause(t *testing.T) {
	t.Parallel()

	f := newQueueFixture(t)
	f.queue(t, "one")
	f.a.setDialogOpen("s", true)
	f.a.endEdit("s")
	_, err := f.a.editQueued("s", itemID(t, f.a, "one"))
	require.NoError(t, err)
	require.True(t, f.a.paused("s"))
	f.a.endEdit("s")
	require.False(t, f.a.paused("s"))
	f.a.setDialogOpen("s", false)
	f.finish(t)
}
