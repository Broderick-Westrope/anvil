package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

const testInstanceID = "inst-test"

// newBackgroundCoordinator returns a coordinator whose top-level sessions
// can run task calls in the background, and its job event store.
func newBackgroundCoordinator(t *testing.T) (*coordinator, fakeEnv, session.Session, *jobevents.Store) {
	t.Helper()
	c, env, parent := newSubagentCallCoordinator(t)
	store, _ := newJobEventsStore()
	c.jobEvents = store
	c.lifetime = t.Context()
	c.endRowDelay = time.Millisecond
	WithBackgroundTasks(testInstanceID, func() bool { return true })(c)
	return c, env, parent, store
}

func backgroundParams(parentID, toolCallID string, agent SessionAgent) subAgentParams {
	p := fixerParams(parentID, toolCallID, agent)
	p.Background = true
	return p
}

// queuedResult waits for the call's result to be queued and claims it.
func queuedResult(t *testing.T, store *jobevents.Store, parentID string) jobevents.ChildResult {
	t.Helper()
	var got []jobevents.ChildResult
	require.Eventually(t, func() bool {
		got, _, _ = store.ClaimNotices(parentID, 5, nil)
		return len(got) > 0
	}, 5*time.Second, time.Millisecond)
	require.Len(t, got, 1)
	return got[0]
}

func TestBackgroundTaskReturnsWhileTheChildRuns(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	release := make(chan struct{})
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		<-release
		return agentResultWithText("all fixed"), nil
	})

	resp, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "in the background")
	require.Regexp(t, subagentIDLine, resp.Content)

	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.True(t, call.Background)
	require.JSONEq(t, `{"delivery":"background","child_session_id":"`+call.SessionID+`"}`, resp.Metadata)
	require.Equal(t, session.SubagentCallRunning, call.State)
	require.Equal(t, testInstanceID, call.InstanceID)
	require.NotZero(t, call.Pid)
	require.True(t, c.SubagentRunning(call.SessionID))
	require.Len(t, c.RunningBackgroundTasks(parent.ID), 1)
	require.True(t, c.IsBusy(), "a running background child keeps the process busy")

	close(release)
	result := queuedResult(t, store, parent.ID)
	require.Equal(t, "msg-1$$call-1", result.CallID)
	require.Equal(t, jobevents.WakeFree, result.Wake)
	require.True(t, strings.HasPrefix(result.Text, `- Subagent fixer-`), result.Text)
	require.Contains(t, result.Text, `(fixer, "Fix") completed:`)
	require.Contains(t, result.Text, "\n  all fixed")
	require.Regexp(t, `\n  subagent_id: fixer-[0-9a-f]{4}$`, result.Text)

	require.Eventually(t, func() bool { return len(c.RunningBackgroundTasks(parent.ID)) == 0 }, 5*time.Second, time.Millisecond)
	require.False(t, c.SubagentRunning(call.SessionID))
	call, err = env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallCompleted, call.State)
	require.Equal(t, result.Text, call.Result)
	require.NotZero(t, call.FinishedAt)
}

func TestBackgroundTaskOutlivesTheToolCall(t *testing.T) {
	t.Parallel()
	c, _, parent, store := newBackgroundCoordinator(t)
	release := make(chan struct{})
	agent := newMockAgent(testProvider, 1000, func(ctx context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
		<-release
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return agentResultWithText("done anyway"), nil
	})

	toolCtx, cancelTool := context.WithCancel(t.Context())
	_, err := c.runSubAgent(toolCtx, backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	cancelTool()
	close(release)

	result := queuedResult(t, store, parent.ID)
	require.Contains(t, result.Text, "done anyway")
}

func TestBackgroundTaskCancelledByHumanDoesNotWake(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(ctx context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return c.CancelSubagent(call.SessionID) }, 5*time.Second, time.Millisecond)

	result := queuedResult(t, store, parent.ID)
	require.Equal(t, jobevents.WakeNever, result.Wake)
	require.False(t, result.Aside, "the parent may redo a cancelled call's work")
	require.Contains(t, result.Text, ") cancelled:")
	require.Contains(t, result.Text, "Subagent cancelled by human.")
	require.Eventually(t, func() bool {
		call, err = env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
		return err == nil && call.State == session.SubagentCallCancelled
	}, 5*time.Second, time.Millisecond)
}

func TestBackgroundTaskFailureWakes(t *testing.T) {
	t.Parallel()
	c, _, parent, store := newBackgroundCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, &fantasy.ProviderError{StatusCode: 400, Title: "bad request"}
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	result := queuedResult(t, store, parent.ID)
	require.Equal(t, jobevents.WakeCapped, result.Wake)
	require.Contains(t, result.Text, ") failed:")
}

func TestBackgroundTaskRunsInTheForegroundWhenTheSessionCantBeWoken(t *testing.T) {
	t.Parallel()
	c, _, parent, store := newBackgroundCoordinator(t)
	WithBackgroundTasks(testInstanceID, func() bool { return false })(c)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("done"), nil
	})

	resp, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	first, rest, _ := strings.Cut(resp.Content, "\n")
	require.Contains(t, first, "ran in the foreground")
	require.Contains(t, rest, "done")
	require.JSONEq(t, `{"child_session_id":"msg-1$$call-1"}`, resp.Metadata, "a foreground run has no delivery to describe")
	got, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Empty(t, got)
}

func TestBackgroundTaskOfASubagentSessionRunsInTheForeground(t *testing.T) {
	t.Parallel()
	c, env, parent, _ := newBackgroundCoordinator(t)
	child, err := env.sessions.CreateTaskSession(t.Context(), "msg-0$$call-0", parent.ID, "child")
	require.NoError(t, err)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("done"), nil
	})

	resp, err := c.runSubAgent(t.Context(), backgroundParams(child.ID, "call-1", agent))
	require.NoError(t, err)
	require.Contains(t, resp.Content, "ran in the foreground")
}

func TestInterruptBackgroundTasksRecordsEachAsInterrupted(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	c.retryDelays = []time.Duration{time.Hour, time.Hour}
	failed := make(chan struct{}, 1)
	backingOff := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		failed <- struct{}{}
		return nil, overloaded()
	})
	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", backingOff))
	require.NoError(t, err)
	<-failed

	reopen := c.InterruptBackgroundTasks(t.Context())
	require.Empty(t, c.RunningBackgroundTasks(""), "interrupting waits for each call to record its end")
	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallInterrupted, call.State)
	result := queuedResult(t, store, parent.ID)
	require.Equal(t, jobevents.WakeNever, result.Wake)
	require.False(t, result.Aside, "the parent may redo an interrupted call's work")
	require.Contains(t, result.Text, "interrupted by an Anvil quit, reload or crash")

	resp, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-2", backingOff))
	require.NoError(t, err)
	require.True(t, resp.IsError, "no background call starts once interrupting began")
	require.Contains(t, resp.Content, "Anvil is exiting")

	reopen()
	resp, err = c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-3", backingOff))
	require.NoError(t, err)
	require.False(t, resp.IsError)
	c.InterruptBackgroundTasks(t.Context())
}

func TestAppendBackgroundTasksSection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	require.Equal(t, "summary", appendBackgroundTasksSection("summary", nil, now))

	got := appendBackgroundTasksSection("summary", []BackgroundTask{
		{Handle: "fixer-3a2f", Description: "Fix the bug", AgentType: "fixer", StartedAt: now.Add(-4 * time.Minute)},
		{Handle: "reviewer-91c0", Description: "Review", AgentType: "reviewer", StartedAt: now.Add(-30 * time.Second)},
	}, now)
	require.Equal(t, "summary\n\n## Background subagents\n\n"+
		"These subagents are still running in the background. Their results arrive as notices on their own; send one a follow-up with `task` and `resume`.\n"+
		"- fixer-3a2f (fixer, \"Fix the bug\") (running 4m00s)\n"+
		"- reviewer-91c0 (reviewer, \"Review\") (running 30s)", got)
}

// flakyEnds fails the first n background end writes.
type flakyEnds struct {
	session.Service
	mu    sync.Mutex
	fails int
}

func (f *flakyEnds) EndBackgroundSubagentCall(ctx context.Context, id, instanceID string, state session.SubagentCallState, result string) (bool, error) {
	f.mu.Lock()
	fail := f.fails > 0
	f.fails--
	f.mu.Unlock()
	if fail {
		return false, errors.New("database is locked")
	}
	return f.Service.EndBackgroundSubagentCall(ctx, id, instanceID, state, result)
}

func TestBackgroundEndWriteIsRetried(t *testing.T) {
	t.Parallel()
	c, _, parent, store := newBackgroundCoordinator(t)
	c.sessions = &flakyEnds{Service: c.sessions, fails: 2}
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("kept"), nil
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.Contains(t, queuedResult(t, store, parent.ID).Text, "kept")
}

func TestBackgroundStateFollowsHowTheCallEnded(t *testing.T) {
	t.Parallel()
	exiting, cancel := context.WithCancelCause(t.Context())
	cancel(errAnvilExiting)
	tc := &taskCall{handle: "fixer-1"}
	failed := fmt.Errorf("stream: %w", &fantasy.ProviderError{StatusCode: 400})

	require.Equal(t, session.SubagentCallCompleted, backgroundState(nil, fantasy.NewTextResponse("done")),
		"a call that finished before quit landed completed")
	require.Equal(t, session.SubagentCallInterrupted, backgroundState(tc.failure(exiting, exiting.Err()), fantasy.NewTextErrorResponse("x")))
	require.Equal(t, session.SubagentCallFailed, backgroundState(tc.failure(t.Context(), failed), fantasy.NewTextErrorResponse("x")),
		"a real failure stays a failure when quit lands during wrap-up")
	require.Equal(t, session.SubagentCallFailed, backgroundState(nil, fantasy.NewTextErrorResponse(noTextOutput)))
}

func TestBackgroundEndWriteThatKeepsFailingIsRetriedByAdoption(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	flaky := &flakyEnds{Service: c.sessions, fails: endRowAttempts}
	c.sessions = flaky
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("kept"), nil
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(c.RunningBackgroundTasks(parent.ID)) == 0 }, 10*time.Second, time.Millisecond)
	got, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Empty(t, got, "nothing is delivered while the row says running")

	c.AdoptBackgroundCalls(t.Context())

	result := queuedResult(t, store, parent.ID)
	require.Contains(t, result.Text, "kept", "the real result, not an interrupted notice")
	require.Equal(t, jobevents.WakeFree, result.Wake)
	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallCompleted, call.State)
}

func TestABackgroundResumeWaitingForTheChildIsNotRegistered(t *testing.T) {
	t.Parallel()
	c, env, parent, _ := newBackgroundCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("done"), nil
	})
	_, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	child, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	sub, err := env.sessions.GetSubagentByHandle(t.Context(), parent.ID, "fixer-"+session.HashID(child.SessionID)[:4])
	require.NoError(t, err)

	// Another call is building its result, so the resume waits for it.
	lease, err := c.leases.acquire(child.SessionID, "", "msg-x$$call-x", func(error) {})
	require.NoError(t, err)
	lease.finalise()
	resume := backgroundParams(parent.ID, "call-2", agent)
	resume.Resume = &sub
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.runSubAgent(t.Context(), resume)
	}()

	require.Never(t, func() bool { return len(c.RunningBackgroundTasks(parent.ID)) > 0 }, 100*time.Millisecond, 5*time.Millisecond,
		"a resume that hasn't got the child yet isn't a running background task")
	c.leases.release(lease)
	<-done
}

func TestChildNoticeHeaders(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		agentType, description, want string
	}{
		"type and description": {agentType: "fixer", description: "Fix it", want: `- Subagent fixer-1 (fixer, "Fix it") completed:`},
		"type only":            {agentType: "fixer", want: "- Subagent fixer-1 (fixer) completed:"},
		"neither":              {want: "- Subagent fixer-1 completed:"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, _, _ := strings.Cut(childNotice("fixer-1", tt.agentType, tt.description, session.SubagentCallCompleted, "done"), "\n")
			require.Equal(t, tt.want, got)
		})
	}
}

func TestSubagentResultBodyUndoesChildNotice(t *testing.T) {
	t.Parallel()
	body := "Done.\n\n  indented code\nLast line"
	notice := childNotice("fixer-1", "fixer", "Fix it", session.SubagentCallFailed, body+"\n")

	require.Equal(t, body, jobevents.SubagentResultBody(notice))
	require.Empty(t, jobevents.SubagentResultBody("- Subagent fixer-1 completed:"), "a header with no result")
	require.Equal(t, "boom", jobevents.SubagentResultBody("boom"), "text with no header is the result")
	require.Equal(t, interruptedText("fixer-1"), jobevents.SubagentResultBody(interruptedNotice("fixer-1", "fixer", "Fix it")))

	closed := notice + "\n\n  " + closeOutcome("fixer-1", session.SubagentCallCompleted, true, nil)
	require.Equal(t, body+"\n\nLead fixer-1 is closed.", jobevents.SubagentResultBody(closed), "a lead_close notice keeps its outcome line")
}

func TestBackgroundTasksSectionWithoutATypeOrDescription(t *testing.T) {
	t.Parallel()
	now := time.Now()
	got := appendBackgroundTasksSection("s", []BackgroundTask{{Handle: "fixer-1", StartedAt: now}}, now)
	require.True(t, strings.HasSuffix(got, "\n- fixer-1 (running 0s)"), got)
}

func TestBackgroundRequesterNamesTheNearestBackgroundAncestor(t *testing.T) {
	t.Parallel()
	c, env, parent, _ := newBackgroundCoordinator(t)
	release := make(chan struct{})
	grandchild := make(chan string, 1)
	inner := newMockAgent(testProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		grandchild <- call.SessionID
		<-release
		return agentResultWithText("inner"), nil
	})
	outer := newMockAgent(testProvider, 1000, func(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		// The background child runs a foreground subagent of its own.
		_, err := c.runSubAgent(ctx, fixerParams(call.SessionID, "call-inner", inner))
		require.NoError(t, err)
		return agentResultWithText("outer"), nil
	})
	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", outer))
	require.NoError(t, err)
	child, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	handle := c.RunningBackgroundTasks(parent.ID)[0].Handle

	nested := <-grandchild
	require.Equal(t, handle, c.BackgroundRequester(child.SessionID))
	require.Equal(t, handle, c.BackgroundRequester(nested), "found from memory, without reading sessions")
	require.Empty(t, c.BackgroundRequester(parent.ID))
	close(release)
}

func TestRunningBackgroundTasksOfOneParent(t *testing.T) {
	t.Parallel()
	var calls backgroundCalls
	now := time.Now()
	older := BackgroundTask{CallID: "call-1", ParentSessionID: "parent-1", StartedAt: now.Add(-time.Minute)}
	newer := BackgroundTask{CallID: "call-2", ParentSessionID: "parent-2", StartedAt: now}
	require.NoError(t, calls.add(&backgroundCall{BackgroundTask: newer}))
	require.NoError(t, calls.add(&backgroundCall{BackgroundTask: older}))

	require.Equal(t, []BackgroundTask{older, newer}, calls.tasks(""), "every parent's, oldest first")
	require.Equal(t, []BackgroundTask{newer}, calls.tasks("parent-2"))
}

func TestBackgroundEndWriteTriesFirstWithoutWaiting(t *testing.T) {
	t.Parallel()
	c, env, parent, _ := newBackgroundCoordinator(t)
	c.endRowDelay = time.Hour
	id, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", testInstanceID, os.Getpid())

	won := make(chan bool, 1)
	go func() {
		ok, _, _ := c.endBackgroundRow(t.Context(), id, callEnd{state: session.SubagentCallCompleted, notice: "done"})
		won <- ok
	}()
	select {
	case ok := <-won:
		require.True(t, ok)
	case <-time.After(5 * time.Second):
		t.Fatal("the first write waited out the retry delay")
	}
}

// TestBackgroundEndWriteLogsEachFailedAttempt captures slog, so it must not
// run in parallel.
func TestBackgroundEndWriteLogsEachFailedAttempt(t *testing.T) {
	c, env, parent, _ := newBackgroundCoordinator(t)
	c.sessions = &flakyEnds{Service: c.sessions, fails: 2}
	id, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", testInstanceID, os.Getpid())
	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })

	won, _, err := c.endBackgroundRow(t.Context(), id, callEnd{state: session.SubagentCallCompleted, notice: "done"})
	require.NoError(t, err)
	require.True(t, won)
	require.Contains(t, logs.String(), "attempt=1 ")
	require.Contains(t, logs.String(), "attempt=2 ")
	require.NotContains(t, logs.String(), "attempt=3 ", "the third attempt landed")
}
