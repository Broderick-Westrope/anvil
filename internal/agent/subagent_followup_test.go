package agent

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestFollowUpReachesARunningChildAtItsNextStep(t *testing.T) {
	t.Parallel()
	f := newResumeFixture(t)
	handle := handleOf(t, f.run(t, "call-1", TaskParams{Prompt: "p", SubagentType: "helper"}).Content)
	<-f.calls

	started := make(chan struct{})
	release := make(chan struct{})
	var attempts []SessionAgentCall
	f.agent.runFunc = func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		attempts = append(attempts, call)
		call.state.acceptedUserID = "persisted"
		if len(attempts) == 1 {
			close(started)
			<-release
		}
		return agentResultWithText("ok"), nil
	}
	done := make(chan fantasy.ToolResponse, 1)
	go func() { done <- f.run(t, "call-2", TaskParams{Prompt: "start", Resume: handle}) }()
	<-started

	resp := f.run(t, "call-3", TaskParams{Prompt: "also do X", Resume: handle})
	require.False(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "next step")
	require.Contains(t, resp.Content, "subagent_id: "+handle)
	require.JSONEq(t, `{"delivery":"queued","child_session_id":"`+attempts[0].SessionID+`"}`, resp.Metadata)
	for _, queued := range f.c.SubagentQueuedMessages(attempts[0].SessionID) {
		require.Equal(t, SteerFromChief, queued.From, "a follow-up isn't the user's steer")
	}

	close(release)
	result := <-done
	require.Len(t, attempts, 2)
	require.Equal(t, []message.InjectionContent{{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: "also do X", CallID: "msg-1$$call-2",
	}}, attempts[1].Injections)
	require.Contains(t, result.Content, "Injected during this run:\n- orchestrator (follow-up): also do X")
}

func TestFollowUpToAFinalisingChildRunsAsAResumeOnceItEnds(t *testing.T) {
	t.Parallel()
	f := newResumeFixture(t)
	handle := handleOf(t, f.run(t, "call-1", TaskParams{Prompt: "p", SubagentType: "helper"}).Content)
	first := <-f.calls

	lease, err := f.c.leases.acquire(first.SessionID, "", "msg-x$$call-x", func(error) {})
	require.NoError(t, err)
	lease.finalise()
	go func() {
		time.Sleep(20 * time.Millisecond)
		f.c.leases.release(lease)
	}()

	resp := f.run(t, "call-2", TaskParams{Prompt: "again", Resume: handle})
	require.False(t, resp.IsError, resp.Content)
	resumed := <-f.calls
	require.Equal(t, message.InjectionKindResume, resumed.Injections[0].Kind)
}

func TestFollowUpCarriedByAnInterruptedAttemptIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	followUp := message.InjectionContent{Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: "x", CallID: "c"}
	// The interrupted attempt never saved its message, so its follow-up
	// went back to the lease.
	lease := &subagentLease{}
	lease.restore(returnable([]message.InjectionContent{followUp}))
	tc := &taskCall{id: "c", lease: lease}

	next := tc.afterInterrupt(SessionAgentCall{Injections: []message.InjectionContent{followUp}}, false)
	require.Equal(t, []message.InjectionContent{followUp}, next.Injections, "delivered from the lease, not also as the restarted attempt's own")
	require.Empty(t, lease.takePending(), "nothing is left to deliver it a second time")
}

func TestUndeliveredFollowUpsAreListedInTheResult(t *testing.T) {
	t.Parallel()
	c, _, parent := newSubagentCallCoordinator(t)
	var childID string
	agent := newMockAgent(testProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		childID = call.SessionID
		require.NoError(t, c.leases.get(childID).followUp("too late"))
		return nil, &fantasy.ProviderError{StatusCode: 400, Title: "bad request"}
	})
	resp, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.Contains(t, resp.Content, "bad request", "the failure stays ahead of the list")
	require.Contains(t, resp.Content, "Follow-ups the subagent never read (it reads them when resumed):\n- too late")
	require.Empty(t, c.TakeReturnedSteers(parent.ID), "follow-ups don't go to the human's composer")
}

func TestAFailedChildReadsItsUnreadFollowUpsWhenResumed(t *testing.T) {
	t.Parallel()
	f := newResumeFixture(t)
	f.agent.runFunc = func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		require.NoError(t, f.c.leases.get(call.SessionID).followUp("also do X"))
		return nil, &fantasy.ProviderError{StatusCode: 400, Title: "bad request"}
	}
	failed := f.run(t, "call-1", TaskParams{Prompt: "p", SubagentType: "helper"})
	require.True(t, failed.IsError)
	handle := handleOf(t, failed.Content)
	f.agent.runFunc = func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		f.calls <- call
		return agentResultWithText("ok"), nil
	}

	resp := f.run(t, "call-2", TaskParams{Prompt: "carry on", Resume: handle})

	require.False(t, resp.IsError, resp.Content)
	require.Equal(t, "carry on", (<-f.calls).Injections[0].Text)
	// A real turn reads the lease's follow-ups at its first step; the mock
	// has no steps, so the call runs again to deliver them.
	require.Equal(t, []message.InjectionContent{{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: "also do X", CallID: "msg-1$$call-2",
	}}, (<-f.calls).Injections, "the follow-up the failed call never delivered")
	f.run(t, "call-3", TaskParams{Prompt: "again", Resume: handle})
	require.Len(t, (<-f.calls).Injections, 1)
	require.Empty(t, f.calls, "it's delivered once")
}

func TestResumeOfAChildAnotherProcessRunsIsRefused(t *testing.T) {
	t.Parallel()
	f := newResumeFixture(t)
	handle := handleOf(t, f.run(t, "call-1", TaskParams{Prompt: "p", SubagentType: "helper"}).Content)
	first := <-f.calls
	require.NoError(t, f.env.sessions.CreateSubagentCall(t.Context(), session.SubagentCall{
		ID: "msg-9$$call-9", SessionID: first.SessionID, Kind: session.SubagentCallResume, Background: true,
		State: session.SubagentCallRunning, InstanceID: "other", Pid: os.Getppid(),
	}))

	resp := f.run(t, "call-2", TaskParams{Prompt: "again", Resume: handle})
	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "another Anvil process")
	require.False(t, f.c.SubagentRunning(first.SessionID), "the refused resume doesn't hold the child")
}

// failingListings fails to list background calls.
type failingListings struct{ session.Service }

func (failingListings) ListPendingBackgroundCalls(context.Context) ([]session.BackgroundCall, error) {
	return nil, errors.New("database is locked")
}

func TestResumeIsRefusedWhenOtherProcessesCantBeChecked(t *testing.T) {
	t.Parallel()
	f := newResumeFixture(t)
	handle := handleOf(t, f.run(t, "call-1", TaskParams{Prompt: "p", SubagentType: "helper"}).Content)
	<-f.calls
	f.c.sessions = failingListings{f.c.sessions}

	resp := f.run(t, "call-2", TaskParams{Prompt: "again", Resume: handle})
	require.True(t, resp.IsError, resp.Content)
}

func TestAFollowUpAtTheEndKeepsTheEarlierResult(t *testing.T) {
	t.Parallel()
	c, _, parent := newSubagentCallCoordinator(t)
	attempts := 0
	agent := newMockAgent(testProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		attempts++
		call.state.acceptedUserID = "persisted"
		if attempts == 1 {
			require.NoError(t, c.leases.get(call.SessionID).followUp("also check the tests"))
			return agentResultWithText("The full review."), nil
		}
		return agentResultWithText("Tests look fine."), nil
	})

	resp, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.Contains(t, resp.Content, "The full review.", "the report the follow-up arrived after isn't lost")
	require.Contains(t, resp.Content, "Tests look fine.")
}

func TestRunningElsewhereOnlyCountsThisChildsLiveCallsInOtherProcesses(t *testing.T) {
	t.Parallel()
	const childID = "msg-1$$call-1"
	tests := map[string]struct {
		rowID, instanceID string
		pid               int
		finished          bool
		refused           bool
	}{
		"running in another process": {rowID: childID, instanceID: "other", pid: os.Getppid(), refused: true},
		"another child's call":       {rowID: "msg-2$$call-2", instanceID: "other", pid: os.Getppid()},
		"a finished call":            {rowID: childID, instanceID: "other", pid: os.Getppid(), finished: true},
		"this process's call":        {rowID: childID, instanceID: testInstanceID, pid: os.Getpid()},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, env, parent, _ := newBackgroundCoordinator(t)
			id, _ := backgroundRow(t, env, parent.ID, tt.rowID, tt.instanceID, tt.pid)
			if tt.finished {
				_, err := env.sessions.EndBackgroundSubagentCall(t.Context(), id, tt.instanceID, session.SubagentCallCompleted, "done")
				require.NoError(t, err)
			}

			err := c.runningElsewhere(t.Context(), childID, "fixer-1")
			if tt.refused {
				require.ErrorIs(t, err, ErrRunningElsewhere)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestResumeWaitingForAFinalisingChildEndsWithItsContext(t *testing.T) {
	t.Parallel()
	c, env, parent := newSubagentCallCoordinator(t)
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("done"), nil
	})
	_, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	call, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	sub, err := env.sessions.GetSubagentByHandle(t.Context(), parent.ID, "fixer-"+session.HashID(call.SessionID)[:4])
	require.NoError(t, err)
	lease, err := c.leases.acquire(call.SessionID, "", "msg-x$$call-x", func(error) {})
	require.NoError(t, err)
	lease.finalise()
	t.Cleanup(func() { c.leases.release(lease) })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	resume := fixerParams(parent.ID, "call-2", agent)
	resume.Resume = &sub
	resp, err := c.runSubAgent(ctx, resume)
	require.NoError(t, err)
	require.True(t, resp.IsError)
	require.Equal(t, "Cancelled while waiting for subagent "+sub.Handle+" to finish.", resp.Content)
}
