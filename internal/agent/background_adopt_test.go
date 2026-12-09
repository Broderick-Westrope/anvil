package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func exitedProcessID(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	require.NoError(t, cmd.Run())
	return cmd.Process.Pid
}

// backgroundRow stores a background call of parentID run by instanceID in
// pid, and returns its ID and handle.
func backgroundRow(t *testing.T, env fakeEnv, parentID, id, instanceID string, pid int) (string, string) {
	t.Helper()
	ctx := t.Context()
	child, err := env.sessions.CreateTaskSession(ctx, id, parentID, "child")
	require.NoError(t, err)
	sub, err := env.sessions.CreateSubagent(ctx, session.Subagent{
		SessionID: child.ID, ParentSessionID: parentID, Origin: session.SubagentOriginTask, AgentType: "fixer", Depth: 2,
	})
	require.NoError(t, err)
	require.NoError(t, env.sessions.CreateSubagentCall(ctx, session.SubagentCall{
		ID: id, SessionID: child.ID, Kind: session.SubagentCallNew, Background: true,
		State: session.SubagentCallRunning, InstanceID: instanceID, Pid: pid,
	}))
	return id, sub.Handle
}

func TestAdoptInterruptsRunningCallsOfDeadInstances(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	id, handle := backgroundRow(t, env, parent.ID, "msg-1$$call-1", "crashed", exitedProcessID(t))
	require.NoError(t, env.sessions.AddCost(t.Context(), id, 0.25))

	c.AdoptBackgroundCalls(t.Context())
	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Len(t, results, 1, "one notice, however many times it adopts")
	require.Equal(t, jobevents.WakeNever, results[0].Wake, "an interrupted child waits for the user")
	require.Contains(t, results[0].Text, "- Subagent "+handle+` (fixer, "child") interrupted:`, "the notice names what the subagent was doing")
	require.Contains(t, results[0].Text, "Resume it with `task` and `resume="+handle+"`.")

	call, err := env.sessions.GetSubagentCall(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallInterrupted, call.State)
	require.Equal(t, results[0].Text, call.Result)
	require.InDelta(t, 0.25, call.Cost, 1e-9)
	got, err := env.sessions.Get(t.Context(), parent.ID)
	require.NoError(t, err)
	require.InDelta(t, 0.25, got.Cost, 1e-9)
}

func TestAdoptQueuesTheStoredNoticeOfAFinishedCall(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	id, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", "crashed", exitedProcessID(t))
	_, err := env.sessions.EndBackgroundSubagentCall(t.Context(), id, "crashed", session.SubagentCallCompleted, "- Subagent x completed:\n  done")
	require.NoError(t, err)

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Len(t, results, 1)
	require.Equal(t, jobevents.WakeNever, results[0].Wake, "a recovered result, however old, waits for the user")
	require.Equal(t, "- Subagent x completed:\n  done", results[0].Text)
}

func TestAdoptLeavesLiveInstancesAlone(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	live, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", "other", os.Getppid())
	own, _ := backgroundRow(t, env, parent.ID, "msg-2$$call-2", testInstanceID, os.Getpid())
	require.NoError(t, c.background.add(&backgroundCall{BackgroundTask: BackgroundTask{CallID: own, ParentSessionID: parent.ID}}))

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Empty(t, results)
	for _, id := range []string{live, own} {
		call, err := env.sessions.GetSubagentCall(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, session.SubagentCallRunning, call.State)
	}
}

func TestAdoptTreatsThisPidUnderAnotherInstanceAsDead(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	backgroundRow(t, env, parent.ID, "msg-1$$call-1", "before-reload", os.Getpid())

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Len(t, results, 1)
}

func TestAdoptInterruptsThisInstancesUnregisteredRunningCalls(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	id, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", testInstanceID, os.Getpid())

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Len(t, results, 1, "a row this process runs no call for is an orphan")
	call, err := env.sessions.GetSubagentCall(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallInterrupted, call.State)
}

func TestAdoptInterruptsACallWhosePidWasReused(t *testing.T) {
	t.Parallel()
	token, ok := jobstore.StartToken(os.Getppid())
	if !ok {
		t.Skip("start tokens aren't known on this platform")
	}
	c, env, parent, store := newBackgroundCoordinator(t)
	ctx := t.Context()
	child, err := env.sessions.CreateTaskSession(ctx, "msg-1$$call-1", parent.ID, "child")
	require.NoError(t, err)
	_, err = env.sessions.CreateSubagent(ctx, session.Subagent{SessionID: child.ID, ParentSessionID: parent.ID, Origin: session.SubagentOriginTask, AgentType: "fixer"})
	require.NoError(t, err)
	// The live process now holding the instance's pid has another start
	// token, so it isn't the instance.
	require.NoError(t, env.sessions.CreateSubagentCall(ctx, session.SubagentCall{
		ID: child.ID, SessionID: child.ID, Kind: session.SubagentCallNew, Background: true,
		State: session.SubagentCallRunning, InstanceID: "rebooted", Pid: os.Getppid(), InstanceStartToken: token + 1,
	}))

	c.AdoptBackgroundCalls(ctx)

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Len(t, results, 1)
}

func TestAdoptQueuesAFinishedResultALiveProcessHolds(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	id, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", "other", os.Getppid())
	_, err := env.sessions.EndBackgroundSubagentCall(t.Context(), id, "other", session.SubagentCallCompleted, "done")
	require.NoError(t, err)

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Len(t, results, 1, "the claim decides who delivers it, so this process may queue it too")
	require.Equal(t, jobevents.WakeNever, results[0].Wake)
}

// adoptFaults fails to load getFails, fails to end endFails, and reports
// endLost as already ended elsewhere.
type adoptFaults struct {
	session.Service
	getFails, endFails, endLost string
}

func (f adoptFaults) GetSubagentCall(ctx context.Context, id string) (session.SubagentCall, error) {
	if id == f.getFails {
		return session.SubagentCall{}, errors.New("database is locked")
	}
	return f.Service.GetSubagentCall(ctx, id)
}

func (f adoptFaults) EndBackgroundSubagentCall(ctx context.Context, id, instanceID string, state session.SubagentCallState, result string) (bool, error) {
	switch id {
	case f.endFails:
		return false, errors.New("database is locked")
	case f.endLost:
		return false, nil
	}
	return f.Service.EndBackgroundSubagentCall(ctx, id, instanceID, state, result)
}

func TestAdoptCarriesOnPastEachCallItSkips(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	ctx := t.Context()
	dead := exitedProcessID(t)
	// Listed in ID order, each skip ahead of the call adopted last.
	backgroundRow(t, env, parent.ID, "msg-1$$call-1", "other", os.Getppid())
	loadFails, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-2", "crashed", dead)
	finished, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-3", "crashed", dead)
	for _, id := range []string{loadFails, finished} {
		_, err := env.sessions.EndBackgroundSubagentCall(ctx, id, "crashed", session.SubagentCallCompleted, "finished")
		require.NoError(t, err)
	}
	unwritten, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-4", testInstanceID, os.Getpid())
	c.background.keepUnwritten(unwritten, callEnd{state: session.SubagentCallCompleted, notice: "kept", parentID: parent.ID})
	endFails, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-5", "crashed", dead)
	endLost, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-6", "crashed", dead)
	last, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-7", "crashed", dead)
	c.sessions = adoptFaults{Service: c.sessions, getFails: loadFails, endFails: endFails, endLost: endLost}

	c.AdoptBackgroundCalls(ctx)

	results, _, _ := store.ClaimNotices(parent.ID, 10, nil)
	var queued []string
	for _, r := range results {
		queued = append(queued, r.CallID)
	}
	require.ElementsMatch(t, []string{finished, unwritten, last}, queued)
}
