package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

func TestARestartingTurnIsNotReportedAsAFailure(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	events := broker.Subscribe(t.Context())
	c.notify = broker
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, ErrRestarting
	}))

	_, err := c.Run(t.Context(), "s", "hi")
	require.ErrorIs(t, err, ErrRestarting)
	select {
	case ev := <-events:
		t.Fatalf("a restarting turn was reported: %+v", ev.Payload)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestARestartingPromptAdmissionStartedIsNotReported(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	reported := make(chan error, 1)
	a.onUnwatchedError = func(_ string, err error) { reported <- err }
	release := a.reserve([]string{"s"})
	a.mu.Lock()
	a.enqueue("s", userJob("one", func(context.Context) (*fantasy.AgentResult, error) { return nil, ErrRestarting }))
	a.mu.Unlock()
	release()

	require.Eventually(t, func() bool { return queueLen(a, "s") == 0 && !a.busy("s") }, time.Second, time.Millisecond)
	require.Never(t, func() bool { return len(reported) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
}

func TestARestartingUserTurnDoesNotPauseThePromptsBehindIt(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	entered, finish := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.submit(t.Context(), "s", userJob("first", func(context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			<-finish
			return nil, ErrRestarting
		}))
		done <- err
	}()
	<-entered
	a.startDrain()
	_, err := a.submit(t.Context(), "s", userJob("next", instantRun("next")))
	require.NoError(t, err)

	close(finish)
	require.ErrorIs(t, <-done, ErrRestarting)
	require.False(t, a.paused("s"), "a restart isn't a failure the queue waits on")
}

func TestABackgroundCallStoppedForARestartKeepsItsRowRunning(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, ErrRestarting
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return c.background.count() == 0 }, 5*time.Second, time.Millisecond)

	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallRunning, call.State, "old binaries never see the row leave running")
	require.Empty(t, call.Result)
	require.False(t, store.HasChildResult("msg-1$$call-1"), "nothing delivers a partial result")
}

func TestAdoptionSkipsARunningCallWithAResumeMarker(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	restarts := restart.NewStore(db.New(env.conn))
	self := jobstore.Runner{InstanceID: testInstanceID, PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
	WithRestarts(restarts, self)(c)
	id, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", testInstanceID, os.Getpid())
	require.NoError(t, restarts.SaveMarker(t.Context(), restart.Marker{Owner: self, SessionID: id, CallID: id}))

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Empty(t, results)
	call, err := env.sessions.GetSubagentCall(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallRunning, call.State)
}

func TestAForegroundCallStoppedForARestartIsNotAFailedToolCall(t *testing.T) {
	t.Parallel()
	c, env, parent := newSubagentCallCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, ErrRestarting
	})

	_, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))

	require.ErrorIs(t, err, ErrRestarting, "the parent's task call defers")
	var stopped *stoppedCall
	require.ErrorAs(t, err, &stopped)
	require.False(t, stopped.resp.IsError, "a caller that can't defer answers with this")
	require.Contains(t, stopped.resp.Content, "restart")
	require.Regexp(t, subagentIDLine, stopped.resp.Content)
	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.Zero(t, call.FinishedAt, "the call resumes after the restart")
}

func newRestartCoordinator(t *testing.T) (*coordinator, fakeEnv, <-chan pubsub.Event[notify.Notification], *restart.Store) {
	t.Helper()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	events := broker.Subscribe(t.Context())
	c.notify = broker
	store := restart.NewStore(db.New(env.conn))
	WithRestarts(store, jobstore.Runner{InstanceID: testInstanceID, PID: os.Getpid(), StartToken: jobstore.SelfStartToken})(c)
	return c, env, events, store
}

func TestAMarkerResumedThreeTimesIsDroppedWithANotice(t *testing.T) {
	t.Parallel()
	c, env, events, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		t.Error("a marker past its attempts was resumed")
		return nil, nil
	}))
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: sess.ID, TurnID: "e1.t1"}))
	markers, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	for range 3 {
		_, err := store.Attempt(t.Context(), markers[0].ID)
		require.NoError(t, err)
	}

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	markers, err = store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, markers)
	select {
	case ev := <-events:
		require.Equal(t, notify.TypeRunFailed, ev.Payload.Type)
		require.Equal(t, sess.ID, ev.Payload.SessionID)
		require.Contains(t, ev.Payload.Error, "restart")
	case <-time.After(time.Second):
		t.Fatal("the dropped resume was never reported")
	}
}

func TestAMarkerOfATaskCallThatNoLongerRunsIsDropped(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	id, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", "old-binary", os.Getpid())
	_, err = env.sessions.EndBackgroundSubagentCall(t.Context(), id, "old-binary", session.SubagentCallInterrupted, "interrupted")
	require.NoError(t, err)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: id, CallID: id}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	markers, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, markers)
}

func TestSessionGrantsSurviveARestart(t *testing.T) {
	t.Parallel()
	c, env, _, _ := newRestartCoordinator(t)
	env.permissions.AutoApproveSession("s1")
	require.NoError(t, env.permissions.GrantSession("s2", "bash", "git *", config.PermissionAllow))
	before := exportGrants(env.permissions)
	require.Len(t, before, 2)

	require.NoError(t, c.Drain(t.Context(), time.Second, DrainOptions{}))
	fresh := permission.NewPermissionService(t.TempDir(), config.YoloOff, nil, nil)
	c.permissions = fresh
	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	require.Equal(t, before, exportGrants(fresh))
}

func exportGrants(s permission.Service) []permission.SessionGrants {
	return s.(interface {
		ExportSessionGrants() []permission.SessionGrants
	}).ExportSessionGrants()
}

func TestHandedBackSteersSurviveARestart(t *testing.T) {
	t.Parallel()
	c, _, _, _ := newRestartCoordinator(t)
	c.handBackSteers("root", "child", []string{"use the v2 API"}, ErrRestarting, LocalClient)

	require.NoError(t, c.Drain(t.Context(), time.Second, DrainOptions{}))
	require.Empty(t, c.TakeReturnedSteers("root"), "the drain carried them out of memory")
	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	got := c.TakeReturnedSteers("root")
	require.Len(t, got, 1)
	require.Equal(t, []string{"use the v2 API"}, got[0].Steers)
	require.Equal(t, "child", got[0].SessionID)
}

func TestDrainRunsItsStartHookOnceNothingNewStarts(t *testing.T) {
	t.Parallel()
	c, _, _, _ := newRestartCoordinator(t)
	var queued bool
	err := c.Drain(t.Context(), time.Second, DrainOptions{AtStart: func() {
		ticket, err := c.admission.submitDetached(t.Context(), "s", userJob("woken", instantRun("woken")))
		require.NoError(t, err)
		queued = ticket.Queued
	}})
	require.NoError(t, err)
	require.True(t, queued, "work the hook causes, such as a killed job's wake, waits for the restart")
}

func TestAbandoningARestartDropsItsMarkersAndPromptsWithANoticeToEachSession(t *testing.T) {
	t.Parallel()
	c, env, events, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: sess.ID, TurnID: "e1.t1"}))
	require.NoError(t, store.CarryPrompts(t.Context(), c.restarts.self, []restart.Prompt{{SessionID: sess.ID, Prompt: "next", Text: "next"}}))
	env.permissions.AutoApproveSession(sess.ID)
	require.NoError(t, c.carryGrants(t.Context()))

	require.NoError(t, c.AbandonRestart(t.Context(), "/repo/wt was removed"))

	markers, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, markers)
	prompts, err := store.Prompts(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, prompts)
	grants, err := store.TakeGrants(t.Context(), testInstanceID, func(string) bool { return true })
	require.NoError(t, err)
	require.Empty(t, grants)
	select {
	case ev := <-events:
		require.Equal(t, notify.TypeRunFailed, ev.Payload.Type)
		require.Equal(t, sess.ID, ev.Payload.SessionID)
		require.Contains(t, ev.Payload.Error, "/repo/wt was removed")
	case <-time.After(time.Second):
		t.Fatal("the session never heard why its turn won't resume")
	}
	select {
	case ev := <-events:
		t.Fatalf("one notice per session, got another: %+v", ev.Payload)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAMarkerWhoseSessionMovedOnIsDroppedWithANotice(t *testing.T) {
	t.Parallel()
	c, env, events, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		t.Error("a marker for a conversation that moved on was resumed")
		return nil, nil
	}))
	msg, err := env.messages.Create(t.Context(), sess.ID, message.CreateMessageParams{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "something else"}}})
	require.NoError(t, err)
	require.NoError(t, env.sessions.MoveLeaf(t.Context(), sess.ID, msg.ID))
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: sess.ID, TurnID: "e1.t1", LeafMessageID: "the-leaf-at-the-stop"}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	markers, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, markers)
	select {
	case ev := <-events:
		require.Equal(t, notify.TypeRunFailed, ev.Payload.Type)
		require.Equal(t, sess.ID, ev.Payload.SessionID)
		require.Contains(t, ev.Payload.Error, "moved on")
	case <-time.After(time.Second):
		t.Fatal("the dropped resume was never reported")
	}
}

func TestAJoinedDrainWaitsForTheDrainItJoinedEvenAfterAReset(t *testing.T) {
	t.Parallel()
	var drains drainOnce
	first, _ := drains.join(time.Second, DrainOptions{})
	joined, isFirst := drains.join(time.Second, DrainOptions{})
	require.False(t, isFirst)
	drains.reset()
	failed := errors.New("carry failed")

	done := make(chan error, 1)
	go func() { done <- joined.wait() }()
	first.finish(failed)

	select {
	case err := <-done:
		require.ErrorIs(t, err, failed)
	case <-time.After(time.Second):
		t.Fatal("the joined drain never saw the first finish")
	}
}

func TestAPromptRestoredThreeTimesIsDroppedWithANotice(t *testing.T) {
	t.Parallel()
	c, env, events, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		t.Error("a prompt past its attempts was restored")
		return nil, nil
	}))
	require.NoError(t, store.CarryPrompts(t.Context(), c.restarts.self, []restart.Prompt{{SessionID: sess.ID, Prompt: "next", Text: "next"}}))
	prompts, err := store.Prompts(t.Context(), testInstanceID)
	require.NoError(t, err)
	for range 3 {
		_, err := store.AttemptCarried(t.Context(), prompts[0].ID)
		require.NoError(t, err)
	}

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	prompts, err = store.Prompts(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, prompts)
	select {
	case ev := <-events:
		require.Equal(t, notify.TypeRunFailed, ev.Payload.Type)
		require.Equal(t, sess.ID, ev.Payload.SessionID)
		require.Contains(t, ev.Payload.Error, "next")
	case <-time.After(time.Second):
		t.Fatal("the dropped prompt was never reported")
	}
}

func ageCarried(t *testing.T, env fakeEnv, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age).UnixMilli()
	for _, table := range []string{"resume_markers", "restart_carry"} {
		_, err := env.conn.ExecContext(t.Context(), "UPDATE "+table+" SET created_at = ?", at)
		require.NoError(t, err)
	}
}

func runFailures(t *testing.T, events <-chan pubsub.Event[notify.Notification], n int) []string {
	t.Helper()
	var got []string
	for range n {
		select {
		case ev := <-events:
			require.Equal(t, notify.TypeRunFailed, ev.Payload.Type)
			got = append(got, ev.Payload.Error)
		case <-time.After(time.Second):
			t.Fatalf("heard %d of %d notices", len(got), n)
		}
	}
	return got
}

func TestAResumeDropsWhatARestartCarriedOverADayAgoWithANotice(t *testing.T) {
	t.Parallel()
	c, env, events, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		t.Error("something a day old was resumed")
		return nil, nil
	}))
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: sess.ID, TurnID: "e1.t1"}))
	require.NoError(t, store.CarryPrompts(t.Context(), c.restarts.self, []restart.Prompt{{SessionID: sess.ID, Prompt: "next", Text: "next"}}))
	ageCarried(t, env, 25*time.Hour)

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	markers, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, markers)
	prompts, err := store.Prompts(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, prompts)
	for _, notice := range runFailures(t, events, 2) {
		require.Contains(t, notice, "a day")
	}
}

func TestAPromptRacingTheEndOfADrainIsCarriedOrRefused(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	const sent = 50
	refused := make(chan error, sent)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range sent {
		wg.Go(func() {
			<-start
			text := fmt.Sprintf("prompt %d", i)
			if _, err := c.SubmitInput(t.Context(), sess.ID, text, QueuedInput{Text: text}); err != nil {
				refused <- err
			}
		})
	}

	require.NoError(t, c.Drain(t.Context(), time.Second, DrainOptions{AtStart: func() { close(start) }}))
	wg.Wait()
	close(refused)

	n := 0
	for err := range refused {
		require.ErrorIs(t, err, ErrRestarting)
		n++
	}
	prompts, err := store.Prompts(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Equal(t, sent, n+len(prompts), "every prompt is carried or refused")
	require.Empty(t, c.QueuedItems(sess.ID), "nothing waits in a host about to exec")
}

func TestAResumeThatFailsBeforeItContinuesKeepsItsMarker(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	ran := make(chan struct{})
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		close(ran)
		return nil, errors.New("provider down")
	}))
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: sess.ID, TurnID: "e1.t1"}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	<-ran
	require.Eventually(t, func() bool { return !c.IsSessionBusy(sess.ID) }, 5*time.Second, time.Millisecond)
	markers, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Len(t, markers, 1, "the next start tries again")
	require.Equal(t, 1, markers[0].Attempts)
}

func TestWorkARestartDropsIsReportedInItsSessionsTranscript(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, store.CarryPrompts(t.Context(), c.restarts.self, []restart.Prompt{{SessionID: sess.ID, Prompt: "next", Text: "next"}}))
	ageCarried(t, env, 25*time.Hour)

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.True(t, msgs[0].IsErrorLike())
	require.Contains(t, msgs[0].FinishPart().Details, `"next"`)
	got, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	require.Equal(t, msgs[0].ID, got.LeafMessageID, "a window opening the session shows it")
}

func TestOnlyAResumeRefusedByAnotherHostsClaimSpendsNoAttempt(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		refuse  func(t *testing.T, c *coordinator, q *db.Queries, sessionID string)
		wantErr error
		kept    bool
	}{
		"another host's claim": {
			refuse: func(t *testing.T, _ *coordinator, q *db.Queries, sessionID string) {
				_, ok, err := jobstore.NewSessionRunners(q, liveOwner()).Claim(t.Context(), sessionID)
				require.NoError(t, err)
				require.True(t, ok)
			},
			wantErr: ErrWrongHost,
			kept:    true,
		},
		"a failing directory check": {
			refuse: func(_ *testing.T, c *coordinator, _ *db.Queries, _ string) {
				c.admission.dirCheck = func() error { return errDirCheckFailed }
			},
			wantErr: errDirCheckFailed,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, env, _, store := newRestartCoordinator(t)
			q := db.New(env.conn)
			c.admission.runners = jobstore.NewSessionRunners(q, c.restarts.self)
			c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
				t.Error("a refused session was resumed")
				return nil, nil
			}))
			sess, err := env.sessions.Create(t.Context(), "Refused", t.TempDir())
			require.NoError(t, err)
			tc.refuse(t, c, q, sess.ID)
			require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: sess.ID, TurnID: "e1.t1"}))
			require.NoError(t, store.CarryPrompts(t.Context(), c.restarts.self, []restart.Prompt{{SessionID: sess.ID, Prompt: "next", Text: "next"}}))

			for range maxResumeAttempts {
				require.ErrorIs(t, c.ResumeAfterRestart(t.Context()), tc.wantErr)
			}
			_ = c.ResumeAfterRestart(t.Context())

			markers, err := store.Markers(t.Context(), testInstanceID)
			require.NoError(t, err)
			prompts, err := store.Prompts(t.Context(), testInstanceID)
			require.NoError(t, err)
			if !tc.kept {
				require.Empty(t, markers)
				require.Empty(t, prompts)
				return
			}
			require.Len(t, markers, 1)
			require.Zero(t, markers[0].Attempts)
			require.Len(t, prompts, 1)
		})
	}
}

var errDirCheckFailed = errors.New("directory check failed")

type runOrder struct {
	mu   sync.Mutex
	runs []string
}

func (o *runOrder) add(run string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.runs = append(o.runs, run)
}

func (o *runOrder) get() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.runs)
}

func TestAResumeAfterRestartRunsBeforeWorkQueuedDuringTheDrain(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	order := &runOrder{}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		order.add("resume")
		return agentResultWithText("ok"), nil
	}))
	sess, err := env.sessions.Create(t.Context(), "Drained", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, c.Drain(t.Context(), time.Minute, DrainOptions{}))
	_, err = c.admission.submitDetached(t.Context(), sess.ID, submission{wake: true, run: func(context.Context) (*fantasy.AgentResult, error) {
		order.add("queued")
		return nil, nil
	}})
	require.NoError(t, err)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: sess.ID, TurnID: "e1.t1"}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	require.Eventually(t, func() bool { return len(order.get()) == 2 }, 5*time.Second, time.Millisecond)
	require.Equal(t, []string{"resume", "queued"}, order.get())
}

func TestADrainStopsWorkThatYieldsAtOnce(t *testing.T) {
	t.Parallel()
	c, _, _, _ := newRestartCoordinator(t)
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := c.admission.submit(t.Context(), "s", submission{exclusive: true, yields: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
			ctx.Value(ownerKey{}).(*submissionOwner).compacting.Store(true)
			close(entered)
			<-ctx.Done()
			return nil, context.Cause(ctx)
		}})
		done <- err
	}()
	<-entered

	started := time.Now()
	require.NoError(t, c.Drain(t.Context(), time.Minute, DrainOptions{}))

	require.ErrorIs(t, <-done, errRestartCancelled)
	require.Less(t, time.Since(started), 10*time.Second, "an idle compaction doesn't get a compaction's drain extension")
}
