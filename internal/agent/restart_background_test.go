package agent

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

func stoppedBackgroundCall(t *testing.T, env fakeEnv, restarts *restart.Store, owner jobstore.Runner, parentID string) (callID, childID string) {
	t.Helper()
	ctx := t.Context()
	callID = "msg-1$$call-1"
	child, err := env.sessions.CreateTaskSession(ctx, callID, parentID, "Fix the parser")
	require.NoError(t, err)
	_, err = env.sessions.CreateSubagent(ctx, session.Subagent{
		SessionID: child.ID, ParentSessionID: parentID, Origin: session.SubagentOriginTask,
		AgentType: "helper", Depth: 2, Provider: reloadTestProvider, Model: reloadTestModel,
	})
	require.NoError(t, err)
	require.NoError(t, env.sessions.CreateSubagentCall(ctx, session.SubagentCall{
		ID: callID, SessionID: child.ID, Kind: session.SubagentCallNew, Background: true,
		State: session.SubagentCallRunning, InstanceID: owner.InstanceID, Pid: owner.PID, InstanceStartToken: owner.StartToken,
	}))
	_, err = env.messages.Create(ctx, child.ID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{
			message.TextContent{Text: "Reading parse.go first."},
			message.ToolCall{ID: "tc-1", Name: "view", Input: `{"file_path":"parse.go"}`, Finished: true},
		},
	})
	require.NoError(t, err)
	_, err = env.messages.Create(ctx, child.ID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "Found the bug in parse.go."}, message.Finish{Reason: message.FinishReasonEndTurn}},
	})
	require.NoError(t, err)
	require.NoError(t, restarts.SaveMarker(ctx, restart.Marker{
		Owner: owner, SessionID: child.ID, CallID: callID, LastStepFinished: true, AgentType: "helper",
	}))
	return callID, child.ID
}

func newBackgroundRestartCoordinator(t *testing.T) (*coordinator, fakeEnv, *restart.Store, *jobevents.Store) {
	t.Helper()
	c, env, _, restarts := newRestartCoordinator(t)
	store, _ := newJobEventsStore()
	c.jobEvents = store
	c.endRowDelay = time.Millisecond
	WithBackgroundTasks(testInstanceID, func() bool { return true })(c)
	return c, env, restarts, store
}

func TestABackgroundCallARestartStoppedResumesOnItsRowWithItsRealResult(t *testing.T) {
	t.Parallel()
	c, env, restarts, store := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	callID, childID := stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	var mu sync.Mutex
	var resumed SessionAgentCall
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		mu.Lock()
		resumed = call
		mu.Unlock()
		return agentResultWithText("Fixed it."), nil
	}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	result := queuedResult(t, store, parent.ID)
	require.Equal(t, callID, result.CallID)
	require.Contains(t, result.Text, "Found the bug in parse.go.\n\n  Fixed it.", "the result keeps the reply from before the restart")
	require.NotContains(t, result.Text, "Reading parse.go first.")
	require.NotContains(t, result.Text, "interrupted")
	call, err := env.sessions.GetSubagentCall(t.Context(), callID)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallCompleted, call.State)
	mu.Lock()
	require.Equal(t, childID, resumed.SessionID)
	require.Len(t, resumed.Injections, 1)
	require.Equal(t, message.InjectionKindRestart, resumed.Injections[0].Kind)
	mu.Unlock()
}

func TestAdoptionLeavesABackgroundCallItsRestartResumes(t *testing.T) {
	t.Parallel()
	c, env, restarts, store := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	release := make(chan struct{})
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		<-release
		return agentResultWithText("Fixed it."), nil
	}))
	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Empty(t, results, "the resumed call is running, so adoption doesn't interrupt it")
	close(release)
	require.NotContains(t, queuedResult(t, store, parent.ID).Text, "interrupted")
}

func malformedBackgroundCall(t *testing.T, c *coordinator, env fakeEnv) session.SubagentCall {
	t.Helper()
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	id := "not-a-task-call-id"
	child, err := env.sessions.CreateTaskSession(t.Context(), id, parent.ID, "child")
	require.NoError(t, err)
	_, err = env.sessions.CreateSubagent(t.Context(), session.Subagent{
		SessionID: child.ID, ParentSessionID: parent.ID, Origin: session.SubagentOriginTask,
		AgentType: "helper", Depth: 2, Provider: reloadTestProvider, Model: reloadTestModel,
	})
	require.NoError(t, err)
	require.NoError(t, env.sessions.CreateSubagentCall(t.Context(), session.SubagentCall{
		ID: id, SessionID: child.ID, Kind: session.SubagentCallNew, Background: true,
		State: session.SubagentCallRunning, InstanceID: testInstanceID, Pid: os.Getpid(),
	}))
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		t.Error("a call with a malformed ID was continued")
		return nil, nil
	}))
	call, err := env.sessions.GetSubagentCall(t.Context(), id)
	require.NoError(t, err)
	return call
}

func TestABackgroundCallWithAMalformedIDIsNotContinued(t *testing.T) {
	t.Parallel()
	c, env, _, _ := newBackgroundRestartCoordinator(t)
	call := malformedBackgroundCall(t, c, env)

	err := c.continueBackgroundCall(t.Context(), call, restart.Marker{})

	require.ErrorContains(t, err, call.ID)
	require.Zero(t, c.background.count())
}

func TestABackgroundCallWhoseContinueFailsKeepsItsMarkerForTheNextStart(t *testing.T) {
	t.Parallel()
	c, env, restarts, _ := newBackgroundRestartCoordinator(t)
	call := malformedBackgroundCall(t, c, env)
	require.NoError(t, restarts.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: call.SessionID, CallID: call.ID}))

	err := c.ResumeAfterRestart(t.Context())

	require.ErrorContains(t, err, call.ID)
	markers, err := restarts.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Len(t, markers, 1)
	require.Equal(t, 1, markers[0].Attempts)
	require.True(t, c.awaitsResume(t.Context(), call.ID), "adoption leaves the call for the next start")
}

func TestABackgroundCallWhoseContinueKeepsFailingIsLeftToAdoption(t *testing.T) {
	t.Parallel()
	c, env, restarts, _ := newBackgroundRestartCoordinator(t)
	call := malformedBackgroundCall(t, c, env)
	require.NoError(t, restarts.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: call.SessionID, CallID: call.ID}))
	markers, err := restarts.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	for range maxResumeAttempts {
		_, err := restarts.Attempt(t.Context(), markers[0].ID)
		require.NoError(t, err)
	}

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	markers, err = restarts.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, markers)
}

func TestABackgroundCallResumesWithTheCallsItsRestartDeferred(t *testing.T) {
	t.Parallel()
	c, env, restarts, store := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	callID, childID := stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	markers, err := restarts.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.NoError(t, restarts.DeleteMarker(t.Context(), markers[0].ID))
	waiting := restart.DeferredCall{ToolCallID: "tc-2", ToolName: "write", Input: `{"file_path":"parse.go"}`}
	require.NoError(t, restarts.SaveMarker(t.Context(), restart.Marker{
		Owner: c.restarts.self, SessionID: childID, CallID: callID, LastStepFinished: true, AgentType: "helper",
		DeferredCalls: []restart.DeferredCall{waiting},
	}))
	var mu sync.Mutex
	var resumed SessionAgentCall
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		mu.Lock()
		resumed = call
		mu.Unlock()
		return agentResultWithText("Fixed it."), nil
	}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	queuedResult(t, store, parent.ID)
	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, resumed.restarted, "the permission prompt the drain withdrew is asked again")
	require.Equal(t, []restart.DeferredCall{waiting}, resumed.restarted.DeferredCalls)
}

func TestAContinuedBackgroundCallKeepsItsMarkerUntilItsTurnContinues(t *testing.T) {
	t.Parallel()
	c, env, restarts, store := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	callID, _ := stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	started, release := make(chan struct{}), make(chan struct{})
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		close(started)
		<-release
		return agentResultWithText("Fixed it."), nil
	}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))
	<-started

	_, kept, err := restarts.CallMarker(t.Context(), callID)
	require.NoError(t, err)
	require.True(t, kept, "a second restart before the child's turn writes its continue resumes it again")
	close(release)
	require.Equal(t, callID, queuedResult(t, store, parent.ID).CallID)
}

func TestALeadsUnreadFollowUpsSurviveARestart(t *testing.T) {
	t.Parallel()
	c, env, restarts, store := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	callID, childID := stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	c.keepUnread(childID, []string{"also do X"})
	require.NoError(t, c.carryFollowUps(t.Context()))
	require.Empty(t, c.takeUnread(childID), "the drain moved them to the store")
	var mu sync.Mutex
	var calls []SessionAgentCall
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		return agentResultWithText("Did X."), nil
	}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	require.Equal(t, callID, queuedResult(t, store, parent.ID).CallID)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, calls, 2)
	require.Equal(t, message.InjectionKindRestart, calls[0].Injections[0].Kind)
	require.Equal(t, []message.InjectionContent{{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: "also do X", CallID: callID,
	}}, calls[1].Injections)
}

func TestFollowUpsADrainCantCarryStayForTheResumeInPlace(t *testing.T) {
	t.Parallel()
	c, env, _, _ := newBackgroundRestartCoordinator(t)
	_, err := env.conn.ExecContext(t.Context(), "DROP TABLE restart_carry")
	require.NoError(t, err)
	c.keepUnread("child", []string{"also do X"})

	require.Error(t, c.carryFollowUps(t.Context()))

	require.Equal(t, []string{"also do X"}, c.takeUnread("child"))
}

func TestARestartDropsTheFollowUpsItCarriedWhenAbandoned(t *testing.T) {
	t.Parallel()
	c, env, restarts, _ := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	_, childID := stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	c.keepUnread(childID, []string{"also do X"})
	require.NoError(t, c.carryFollowUps(t.Context()))

	require.NoError(t, c.AbandonRestart(t.Context(), "the new binary failed"))

	left, err := restarts.TakeFollowUps(t.Context(), testInstanceID, func(string) bool { return true })
	require.NoError(t, err)
	require.Empty(t, left)
}

// holdMarkers moves every marker of the instance from the table into the
// store's memory, as a drain whose writes the table refused leaves them.
func holdMarkers(t *testing.T, env fakeEnv, restarts *restart.Store) {
	t.Helper()
	saved, err := restarts.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	_, err = env.conn.ExecContext(t.Context(), "DELETE FROM resume_markers")
	require.NoError(t, err)
	_, err = env.conn.ExecContext(t.Context(), "ALTER TABLE resume_markers RENAME TO resume_markers_away")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = env.conn.ExecContext(context.Background(), "ALTER TABLE resume_markers_away RENAME TO resume_markers")
	})
	for _, m := range saved {
		require.ErrorIs(t, restarts.SaveMarker(t.Context(), m), restart.ErrHeld)
	}
}

func TestABackgroundCallWhoseMarkerIsHeldResumesInPlace(t *testing.T) {
	t.Parallel()
	c, env, restarts, store := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	callID, childID := stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	holdMarkers(t, env, restarts)
	var mu sync.Mutex
	var resumed []string
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		mu.Lock()
		resumed = append(resumed, call.SessionID)
		mu.Unlock()
		return agentResultWithText("Fixed it."), nil
	}))

	require.Error(t, c.ResumeAfterRestart(t.Context()), "the table still can't be read")

	result := queuedResult(t, store, parent.ID)
	require.Equal(t, callID, result.CallID)
	require.Contains(t, result.Text, "Fixed it.")
	mu.Lock()
	require.Equal(t, []string{childID}, resumed)
	mu.Unlock()
}

func TestTheNextDrainWritesAMarkerAnEarlierOneHeld(t *testing.T) {
	t.Parallel()
	c, env, restarts, _ := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	callID, _ := stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	holdMarkers(t, env, restarts)
	require.ErrorContains(t, c.Drain(t.Context(), time.Second, DrainOptions{}), "couldn't save the resume markers of 1 stopped turns")
	c.drains.reset()
	_, err = env.conn.ExecContext(t.Context(), "ALTER TABLE resume_markers_away RENAME TO resume_markers")
	require.NoError(t, err)

	require.NoError(t, c.Drain(t.Context(), time.Second, DrainOptions{}))

	var n int
	require.NoError(t, env.conn.QueryRowContext(t.Context(), "SELECT count(*) FROM resume_markers WHERE call_id = ?", callID).Scan(&n))
	require.Equal(t, 1, n, "the held marker is in the table, so it survives the exec")
}

func TestADrainWaitsOnlyForTheBackgroundCallsItStopped(t *testing.T) {
	t.Parallel()
	var calls backgroundCalls
	stopped := &backgroundCall{BackgroundTask: BackgroundTask{CallID: "stopped"}, done: make(chan struct{})}
	backingOff := &backgroundCall{BackgroundTask: BackgroundTask{CallID: "backing-off"}, done: make(chan struct{})}
	require.NoError(t, calls.add(stopped))
	require.NoError(t, calls.add(backingOff))

	go func() {
		time.Sleep(20 * time.Millisecond)
		stopped.closeDone()
	}()
	require.Empty(t, calls.waitEnded(t.Context(), 5*time.Second, []string{"stopped", "ended-already"}), "a call that wasn't stopped doesn't hold the drain")
	require.Equal(t, []string{"backing-off"}, calls.waitEnded(t.Context(), 10*time.Millisecond, []string{"backing-off", "stopped"}))
}

func TestADrainThatFindsTurnsIdleStillWaitsForTheCallsItStopped(t *testing.T) {
	t.Parallel()
	c, _, _, _ := newBackgroundRestartCoordinator(t)
	stopped := &backgroundCall{BackgroundTask: BackgroundTask{CallID: "stopped"}, done: make(chan struct{})}
	require.NoError(t, c.background.add(stopped))
	retrying := &backgroundCall{BackgroundTask: BackgroundTask{CallID: "stopped-before-and-retrying-now"}, done: make(chan struct{})}
	require.NoError(t, c.background.add(retrying))
	c.restarts.stoppedCalls.Store("stopped-before-and-retrying-now", struct{}{})
	stopIt := func() {
		c.restarts.stoppedCalls.Store("stopped", struct{}{})
		go func() {
			time.Sleep(50 * time.Millisecond)
			stopped.closeDone()
		}()
	}

	began := time.Now()
	require.NoError(t, c.Drain(t.Context(), DefaultDrainDeadline, DrainOptions{AtStart: stopIt}))
	require.Less(t, time.Since(began), drainUnwindWait, "a call an earlier drain stopped doesn't hold this one")

	select {
	case <-stopped.done:
	default:
		t.Fatal("the drain returned while a call it stopped still held its subagent")
	}
}

func TestSavingACallsResumeMarkerRecordsTheCallAsStopped(t *testing.T) {
	t.Parallel()
	c, env, store, _ := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	child, err := env.sessions.CreateTaskSession(t.Context(), "msg-1$$call-1", parent.ID, "Fix the parser")
	require.NoError(t, err)

	c.restarts.saveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: child.ID, CallID: "msg-1$$call-1"})
	c.restarts.saveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: parent.ID})

	markers, err := store.Markers(t.Context(), c.restarts.self.InstanceID)
	require.NoError(t, err)
	require.Len(t, markers, 2)
	var stopped []any
	c.restarts.stoppedCalls.Range(func(id, _ any) bool {
		stopped = append(stopped, id)
		return true
	})
	require.Equal(t, []any{"msg-1$$call-1"}, stopped)
}
