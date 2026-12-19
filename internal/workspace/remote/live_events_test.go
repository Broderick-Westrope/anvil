package remote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
)

func TestAttachReadsTheInstanceState(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("instance.get", api.InstanceState{Ready: true, QueuedTotal: 3})

	w := attach(t, f)

	require.True(t, w.AgentIsReady())
	require.Equal(t, 3, w.AgentQueuedPromptsTotal())
}

func TestAttachFailsWhenTheInstanceStateCantBeRead(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("instance.get", "no instance")

	_, err := remoteAttach(t, f)

	require.ErrorContains(t, err, "no instance")
}

func TestChiefSessionIDIsTheInstancesFirstChief(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.info.Instance.ChiefSessionIDs = []string{"chief", "other"}

	require.Equal(t, "chief", attach(t, f).ChiefSessionID())
}

func TestChiefSessionIDIsEmptyWithoutAChief(t *testing.T) {
	t.Parallel()

	require.Empty(t, attach(t, newFakeServer(t)).ChiefSessionID())
}

func TestStreamReconnectsFromItsCursorWhenTheStreamDrops(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	f.publish(t, api.SessionScope("a"), api.EventSessionBusy, api.SessionBusy{SessionID: "a", Busy: true})
	settle(t, w)

	f.dropStreams()
	f.publish(t, api.SessionScope("b"), api.EventSessionBusy, api.SessionBusy{SessionID: "b", Busy: true})

	require.Eventually(t, func() bool { return w.AgentIsSessionBusy("b") }, 5*time.Second, 10*time.Millisecond)
	require.True(t, w.AgentIsSessionBusy("a"))
}

func TestASnapshotCarriesConfigAndRunningSteps(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("config.get", api.Config{LastPermissionTriage: 1000})
	w := attach(t, f)
	stream(t, w)

	f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{
		api.ScopeProject:      {Config: &api.Config{LastPermissionTriage: 7000}},
		api.ScopeGlobal:       {},
		api.SessionScope("s"): {BusyState: &api.SessionBusy{SessionID: "s", RunningStepMessageID: "m1"}},
	}})
	settle(t, w)

	require.Equal(t, time.Unix(7, 0), w.PermissionLastTriage())
	require.Empty(t, f.callsTo("config.get"))
	require.True(t, w.AgentIsStepRunning("m1"))
	require.False(t, w.AgentIsStepRunning("m2"))
}

func TestASnapshotCarriesEachSessionsBusyState(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{
		api.SessionScope("busy"): {BusyState: &api.SessionBusy{SessionID: "busy", Busy: true}},
		api.SessionScope("idle"): {BusyState: &api.SessionBusy{SessionID: "idle"}},
	}})
	settle(t, w)

	require.True(t, w.AgentIsSessionBusy("busy"))
	require.False(t, w.AgentIsSessionBusy("idle"))
}

func TestPermissionResolvedReportsItsOutcome(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		outcome string
		want    permission.PermissionNotification
	}{
		"granted":  {outcome: api.PermissionGranted, want: permission.PermissionNotification{ToolCallID: "tc", Granted: true}},
		"denied":   {outcome: api.PermissionDenied, want: permission.PermissionNotification{ToolCallID: "tc", Denied: true}},
		"deferred": {outcome: api.PermissionDeferred, want: permission.PermissionNotification{ToolCallID: "tc", Deferred: true}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			msgs := stream(t, w)

			f.publish(t, api.ScopeGlobal, api.EventPermissionResolved, api.PermissionResolved{ToolCallID: "tc", Outcome: tc.outcome})
			settle(t, w)

			var got []permission.PermissionNotification
			for _, m := range drain(msgs) {
				if ev, ok := m.(pubsub.Event[permission.PermissionNotification]); ok {
					got = append(got, ev.Payload)
				}
			}
			require.Equal(t, []permission.PermissionNotification{tc.want}, got)
		})
	}
}

func TestBackgroundTasksFollowTheStream(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	start := time.Unix(100, 0).UTC()

	f.publish(t, api.ScopeGlobal, api.EventBackgroundTaskChanged, api.BackgroundTask{CallID: "a", ParentSessionID: "p1", StartedAt: start})
	f.publish(t, api.ScopeGlobal, api.EventBackgroundTaskChanged, api.BackgroundTask{CallID: "b", ParentSessionID: "p2", StartedAt: start.Add(time.Second)})
	f.publish(t, api.ScopeGlobal, api.EventBackgroundTaskChanged, api.BackgroundTask{CallID: "c", ParentSessionID: "p2", StartedAt: start.Add(2 * time.Second)})
	f.publish(t, api.ScopeGlobal, api.EventBackgroundTaskChanged, api.BackgroundTask{CallID: "c", Removed: true})
	settle(t, w)

	callIDs := func(parent string) []string {
		var ids []string
		for _, task := range w.AgentRunningBackgroundTasks(parent) {
			ids = append(ids, task.CallID)
		}
		return ids
	}
	require.Equal(t, []string{"a", "b"}, callIDs(""))
	require.Equal(t, []string{"a"}, callIDs("p1"))
}

func TestReturnedSteersNudgeOnlyTheWindowThatSentThem(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		client string
		nudged bool
	}{
		"this window":    {client: "tui", nudged: true},
		"another window": {client: "other", nudged: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			msgs := stream(t, w)

			f.publish(t, api.SessionScope("root"), api.EventReturnedSteersChanged, api.ReturnedSteers{
				RootSessionID: "root", Items: []api.SteersReturned{{ID: "1", Client: tc.client}},
			})
			settle(t, w)

			var nudged bool
			for _, m := range drain(msgs) {
				if ev, ok := m.(pubsub.Event[agent.SubagentSteersReturned]); ok && ev.Payload.RootSessionID == "root" {
					nudged = true
				}
			}
			require.Equal(t, tc.nudged, nudged)
		})
	}
}

func TestTakeReturnedSteersAcksOnlyThisWindowsSteers(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	f.publish(t, api.SessionScope("root"), api.EventReturnedSteersChanged, api.ReturnedSteers{
		RootSessionID: "root",
		Items: []api.SteersReturned{
			{Client: "tui"},
			{ID: "theirs", Client: "other"},
			{ID: "mine", RootSessionID: "root", Steers: []string{"hi"}, Client: "tui"},
		},
	})
	settle(t, w)

	taken := w.AgentTakeReturnedSteers("root")

	require.Equal(t, []agent.SubagentSteersReturned{{ID: "mine", RootSessionID: "root", Steers: []string{"hi"}, Client: "tui"}}, taken)
	acks := f.callsTo("steers.ack")
	require.Len(t, acks, 1)
	require.Equal(t, []any{"mine"}, acks[0]["ids"])
}

func TestTakeReturnedSteersWithNoneOfItsOwnCallsNothing(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)

	require.Nil(t, w.AgentTakeReturnedSteers("root"))
	require.Empty(t, f.callsTo("steers.ack"))
}

func TestAFailedAckStillHandsTheSteersBackOnce(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("steers.ack", "response lost")
	w := attach(t, f)
	stream(t, w)
	mine := api.SteersReturned{ID: "mine", RootSessionID: "root", Steers: []string{"hi"}, Client: "tui"}
	f.publish(t, api.SessionScope("root"), api.EventReturnedSteersChanged, api.ReturnedSteers{RootSessionID: "root", Items: []api.SteersReturned{mine}})
	settle(t, w)

	require.Equal(t, []agent.SubagentSteersReturned{{ID: "mine", RootSessionID: "root", Steers: []string{"hi"}, Client: "tui"}}, w.AgentTakeReturnedSteers("root"),
		"the text comes from the stream's copy, whatever the ack does")
	require.Empty(t, w.AgentTakeReturnedSteers("root"), "a second take only acks again")
	require.Len(t, f.callsTo("steers.ack"), 2)

	f.publish(t, api.SessionScope("root"), api.EventReturnedSteersChanged, api.ReturnedSteers{RootSessionID: "root"})
	f.publish(t, api.SessionScope("root"), api.EventReturnedSteersChanged, api.ReturnedSteers{RootSessionID: "root", Items: []api.SteersReturned{
		{ID: "next", RootSessionID: "root", Steers: []string{"again"}, Client: "tui"},
	}})
	settle(t, w)
	require.Equal(t, []agent.SubagentSteersReturned{{ID: "next", RootSessionID: "root", Steers: []string{"again"}, Client: "tui"}}, w.AgentTakeReturnedSteers("root"))
}

func TestSessionJobsIncludeJobsOfSessionsBelowIt(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, api.ScopeProject, api.EventJobChanged, api.Job{ID: "1", SessionID: "s"})
	f.publish(t, api.ScopeProject, api.EventJobChanged, api.Job{ID: "2", SessionID: "child", AncestorSessionIDs: []string{"s"}, Done: true})
	f.publish(t, api.ScopeProject, api.EventJobChanged, api.Job{ID: "3", SessionID: "other"})
	f.publish(t, api.ScopeProject, api.EventJobChanged, api.Job{ID: "4", SessionID: "s"})
	f.publish(t, api.ScopeProject, api.EventJobChanged, api.Job{ID: "4", Removed: true})
	settle(t, w)

	var session, running []string
	for _, j := range w.ListSessionJobs("s") {
		session = append(session, j.ID)
	}
	for _, j := range w.RunningJobs() {
		running = append(running, j.ID)
	}
	require.Equal(t, []string{"1", "2"}, session)
	require.Equal(t, []string{"1", "3"}, running)
}

func TestLSPStateCountsEveryDiagnosticSeverity(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, api.ScopeProject, api.EventLSPChanged, api.LSPState{
		Name: "gopls", State: "ready", Diagnostics: api.LSPDiagnostics{Errors: 1, Warnings: 2, Info: 4, Hints: 8},
	})
	settle(t, w)

	require.Equal(t, 15, w.LSPGetStates()["gopls"].DiagnosticCount)
	require.Equal(t, 2, w.LSPGetDiagnosticCounts("gopls").Warning)
}

func TestSubagentCallsFollowTheStream(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, api.SessionScope("p"), api.EventSubagentCallChanged, api.SubagentCallChanged{
		CallID: "c1", SessionID: "child", State: "running", UpdatedAt: 1,
		PendingSteers: []api.PendingSteer{{ID: "s1", Text: "go"}},
	})
	f.publish(t, api.SessionScope("p"), api.EventSubagentCallChanged, api.SubagentCallChanged{
		CallID: "c2", SessionID: "quiet", State: "running", UpdatedAt: 1,
	})
	settle(t, w)

	require.True(t, w.AgentSubagentRunning("child"))
	require.False(t, w.AgentSubagentRunning("nobody"))
	require.Equal(t, []agent.PendingSteer{{ID: "s1", Text: "go"}}, w.AgentSubagentQueuedMessages("child"))
	require.Nil(t, w.AgentSubagentQueuedMessages("quiet"))
	require.Nil(t, w.AgentSubagentQueuedMessages("nobody"))
}

func TestMCPStatesFollowTheStream(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, api.ScopeProject, api.EventMCPChanged, api.MCPChanged{Kind: "needs_auth", Name: "locked", State: "error"})
	f.publish(t, api.ScopeProject, api.EventMCPChanged, api.MCPChanged{Kind: "state_changed", Name: "open", State: "connected", Tools: 2})
	settle(t, w)

	states := w.MCPGetStates()
	require.True(t, states["locked"].NeedsAuth)
	require.False(t, states["open"].NeedsAuth)
	require.Equal(t, 2, states["open"].Counts.Tools)
}

func TestBranchSummaryRunningFollowsTheStream(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, api.SessionScope("a"), api.EventBranchSummaryChanged, api.BranchSummaryChanged{SessionID: "a", State: "running"})
	f.publish(t, api.SessionScope("b"), api.EventBranchSummaryChanged, api.BranchSummaryChanged{SessionID: "b", State: "done"})
	settle(t, w)

	require.True(t, w.AgentBranchSummaryRunning("a"))
	require.False(t, w.AgentBranchSummaryRunning("b"))
}

func TestAgentCallRunningIsTheServersAnswer(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{true, false} {
		f := newFakeServer(t)
		f.result("subagent_call.running", running)

		require.Equal(t, running, attach(t, f).AgentCallRunning(sessionCall()))
	}
}

func TestAgentCallRunningIsFalseWhenTheServerFails(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent_call.running", true)
	f.fail("subagent_call.running", "down")

	require.False(t, attach(t, f).AgentCallRunning(sessionCall()))
}

func TestQueuedItemsBySessionComeFromTheReloadPreview(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("instance.reload_preview", api.ReloadPreview{QueuedBySession: map[string][]api.QueuedItem{
		"s": {{ID: "q1", Input: api.QueuedInput{Text: "next"}}},
	}})

	got := attach(t, f).AgentQueuedItemsBySession()

	require.Equal(t, map[string][]agent.QueuedItem{"s": {{ID: "q1", Input: agent.QueuedInput{Text: "next"}}}}, got)
}

func TestBackgroundRequesterIsTheServersAnswer(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("background.requester", "chief")

	require.Equal(t, "chief", attach(t, f).AgentBackgroundRequester("s"))
}

func TestAStalledReadGivesUpInsteadOfFreezingTheTUI(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.stall("background.requester")
	w := attach(t, f)

	done := make(chan string)
	go func() { done <- w.AgentBackgroundRequester("s") }()

	select {
	case got := <-done:
		require.Empty(t, got)
	case <-time.After(15 * time.Second):
		t.Fatal("a read the TUI makes from Update must have a deadline")
	}
}

func TestAFailedQueueReadIsEmptyAndReadAgainNextTime(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.get", api.Queue{SessionID: "s", Paused: true, Items: []api.QueuedItem{{ID: "q1"}}})
	f.fail("queue.get", "down")
	w := attach(t, f)

	require.Zero(t, w.AgentQueuedPrompts("s"))
	require.False(t, w.AgentQueuePaused("s"))

	f.heal("queue.get")
	require.Equal(t, 1, w.AgentQueuedPrompts("s"), "a failed read isn't kept as the session's queue")
	require.True(t, w.AgentQueuePaused("s"))
}

// A resync snapshot that no longer lists a taken steer means the server
// acked it, so the window forgets it, as it does on a returned-steers event.
func TestAResyncForgetsTakenSteersTheServerNoLongerHolds(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	mine := api.SteersReturned{ID: "mine", RootSessionID: "root", Steers: []string{"hi"}, Client: "tui"}
	f.publish(t, api.SessionScope("root"), api.EventReturnedSteersChanged, api.ReturnedSteers{RootSessionID: "root", Items: []api.SteersReturned{mine}})
	settle(t, w)
	require.Len(t, w.AgentTakeReturnedSteers("root"), 1)

	f.publish(t, api.ScopeGlobal, api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{api.ScopeSessionPrefix + "*": {}}})
	f.publish(t, api.ScopeGlobal, api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{
		api.ScopeSessionPrefix + "*": {ReturnedSteers: []api.ReturnedSteers{{RootSessionID: "root", Items: []api.SteersReturned{mine}}}},
	}})
	settle(t, w)

	require.Len(t, w.AgentTakeReturnedSteers("root"), 1, "a steer returned again after the resync is handed back again")
}

func TestABusyEventListsTheSessionsDeferredToolCalls(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, api.SessionScope("s"), api.EventSessionBusy, api.SessionBusy{SessionID: "s", DeferredToolCallIDs: []string{"tc1", "tc2"}})
	settle(t, w)
	require.Equal(t, []string{"tc1", "tc2"}, w.AgentDeferredToolCalls("s"))

	f.publish(t, api.SessionScope("s"), api.EventSessionBusy, api.SessionBusy{SessionID: "s", Busy: true, TurnID: "e2.t1"})
	settle(t, w)
	require.Empty(t, w.AgentDeferredToolCalls("s"))
}

func TestASnapshotListsEachSessionsDeferredToolCalls(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{
		api.ScopeGlobal:       {BusyStates: []api.SessionBusy{{SessionID: "a", DeferredToolCallIDs: []string{"tc1"}}}},
		api.SessionScope("b"): {BusyState: &api.SessionBusy{SessionID: "b", DeferredToolCallIDs: []string{"tc2"}}},
	}})
	settle(t, w)

	require.Equal(t, []string{"tc1"}, w.AgentDeferredToolCalls("a"))
	require.Equal(t, []string{"tc2"}, w.AgentDeferredToolCalls("b"))
}
