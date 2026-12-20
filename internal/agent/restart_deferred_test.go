package agent_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func taskInput(agentType, prompt string) string {
	return `{"subagent_type":"` + agentType + `","prompt":"` + prompt + `","description":"` + prompt + `"}`
}

func toolResults(t *testing.T, f *branchfixture.Fixture, sessionID string) []message.ToolResult {
	t.Helper()
	msgs, err := f.Messages.List(f.Context, sessionID)
	require.NoError(t, err)
	var out []message.ToolResult
	for _, m := range msgs {
		out = append(out, m.ToolResults()...)
	}
	return out
}

func drainDuring(t *testing.T, f *branchfixture.Fixture, sessionID string, first branchfixture.Response) agent.TurnEvent {
	t.Helper()
	ends := observeTurnEnds(f)
	started, release := make(chan struct{}), make(chan struct{})
	first.Started, first.Release = started, release
	f.Provider.Enqueue(first)
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "go", agent.QueuedInput{Text: "go"})
	require.NoError(t, err)
	<-started
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	close(release)
	end := ends.wait(t, ticket.TurnID)
	require.ErrorIs(t, end.Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	return end
}

func resumeAndSettle(t *testing.T, f *branchfixture.Fixture, sessionID string, want int) []branchfixture.Request {
	t.Helper()
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) >= want && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)
	requests := f.Provider.Requests()
	require.Equal(t, want, len(requests))
	return requests
}

func TestATaskCallMadeDuringTheDrainStartsItsChildAfterTheResume(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	input := taskInput("fixer", "fix it")

	drainDuring(t, f, sessionID, branchfixture.Response{ToolName: "task", ToolInput: input})

	require.Equal(t, 1, len(f.Provider.Requests()), "the child doesn't start during the drain")
	require.Empty(t, toolResults(t, f, sessionID), "a deferred call has no result yet")
	got := markers(t, f)
	require.Len(t, got, 1)
	require.Equal(t, []restart.DeferredCall{{ToolCallID: "tool_local", ToolName: "task", Input: input}}, got[0].DeferredCalls)

	f.Provider.Enqueue(branchfixture.Response{Text: "fixed it"}, branchfixture.Response{Text: "parent done"})
	requests := resumeAndSettle(t, f, sessionID, 4)

	require.Contains(t, requests[1].Body, "You are fixer.")
	require.Contains(t, requests[2].Body, "Anvil restarted for an update")
	require.Contains(t, requests[2].Body, "fixed it")
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 1)
	require.Equal(t, "tool_local", results[0].ToolCallID)
	require.False(t, results[0].IsError)
	require.Contains(t, results[0].Content, "fixed it")
	require.Empty(t, markers(t, f))
}

func waitForPrompt(t *testing.T, f *branchfixture.Fixture, skip string) permission.PendingPermission {
	t.Helper()
	var got permission.PendingPermission
	require.Eventually(t, func() bool {
		for _, p := range f.Permissions.(permission.PendingLister).PendingRequests() {
			if p.ID != skip {
				got = p
				return true
			}
		}
		return false
	}, 10*time.Second, 5*time.Millisecond)
	return got
}

func TestAPromptWaitingAtTheDrainIsAskedAgainAfterTheResume(t *testing.T) {
	hookLog := filepath.Join(t.TempDir(), "hook.log")
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithOrchestratorTools("write"),
		branchfixture.WithPreToolUseHook(config.HookConfig{Matcher: "^write$", Command: "echo ran >> " + hookLog}))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	input := `{"file_path":"out.txt","content":"hi\n"}`
	f.Provider.Enqueue(branchfixture.Response{ToolName: "write", ToolInput: input})
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "write it", agent.QueuedInput{Text: "write it"})
	require.NoError(t, err)
	first := waitForPrompt(t, f, "")

	drained := startDrain(t, f, sessionID, 2*time.Minute)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)

	got := markers(t, f)
	require.Len(t, got, 1)
	require.Equal(t, []restart.DeferredCall{{ToolCallID: "tool_local", ToolName: "write", Input: input, HooksRan: true, HookMetadata: got[0].DeferredCalls[0].HookMetadata}}, got[0].DeferredCalls)
	require.NotEmpty(t, got[0].DeferredCalls[0].HookMetadata)
	require.Empty(t, toolResults(t, f, sessionID))

	f.Provider.Enqueue(branchfixture.Response{Text: "written"})
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	again := waitForPrompt(t, f, first.ID)
	require.Equal(t, "tool_local", again.ToolCallID)
	require.True(t, f.Permissions.(permission.Answerer).Answer(again.ID, "", true, ""))
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) == 3 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	ran, err := os.ReadFile(hookLog)
	require.NoError(t, err)
	require.Equal(t, "ran\n", string(ran), "the hooks run once")
	written, err := os.ReadFile(filepath.Join(f.Config.WorkingDir(), "out.txt"))
	require.NoError(t, err)
	require.Equal(t, "hi\n", string(written))
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 1)
	require.Equal(t, "tool_local", results[0].ToolCallID)
	require.False(t, results[0].IsError, results[0].Content)
	require.Contains(t, results[0].Metadata, `"hook"`)
}

func TestAForegroundChainCaughtByTheDrainResumesFromTheDeepestChild(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()),
		branchfixture.WithAgentDelegating("coder", "helper"), branchfixture.WithAgentDelegating("helper", "fixer"), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	started, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "task", ToolInput: taskInput("coder", "code it")},
		branchfixture.Response{ToolName: "task", ToolInput: taskInput("helper", "help")},
		branchfixture.Response{ToolName: "view", ToolInput: `{"file_path":"missing.txt"}`, Started: started, Release: release},
	)
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "go", agent.QueuedInput{Text: "go"})
	require.NoError(t, err)
	<-started
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	close(release)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	require.Len(t, markers(t, f), 3, "each turn of the chain keeps a marker")
	require.Empty(t, toolResults(t, f, sessionID))

	f.Provider.Enqueue(
		branchfixture.Response{Text: "helper done"},
		branchfixture.Response{Text: "coder done"},
		branchfixture.Response{Text: "parent done"},
	)
	requests := resumeAndSettle(t, f, sessionID, 7)

	require.Contains(t, requests[3].Body, "You are helper.")
	require.Contains(t, requests[3].Body, "Anvil restarted for an update")
	require.Contains(t, requests[4].Body, "You are coder.")
	require.Contains(t, requests[4].Body, "helper done")
	require.NotContains(t, requests[5].Body, "You are coder.")
	require.Contains(t, requests[5].Body, "coder done")
	helperRuns := 0
	for _, r := range requests {
		if strings.Contains(r.Body, "You are helper.") {
			helperRuns++
		}
	}
	require.Equal(t, 2, helperRuns, "the helper runs once after the resume")
	require.True(t, strings.Contains(requests[4].Body, `"name":"task"`), "the coder can still delegate")
	require.False(t, strings.Contains(requests[3].Body, `"name":"task"`), "the resumed helper keeps its depth, too deep to delegate")
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 1)
	require.Contains(t, results[0].Content, "coder done")
	require.Empty(t, markers(t, f))
}

func TestParallelTaskCallsDeferredInOneStepRunAtOnceAfterTheResume(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	calls := []branchfixture.ToolUse{
		{Name: "task", Input: taskInput("fixer", "one")},
		{Name: "task", Input: taskInput("fixer", "two")},
		{Name: "task", Input: taskInput("fixer", "three")},
	}

	drainDuring(t, f, sessionID, branchfixture.Response{Tools: calls})

	got := markers(t, f)
	require.Len(t, got, 1)
	require.Equal(t, []restart.DeferredCall{
		{ToolCallID: "tool_local", ToolName: "task", Input: calls[0].Input},
		{ToolCallID: "tool_local_2", ToolName: "task", Input: calls[1].Input},
		{ToolCallID: "tool_local_3", ToolName: "task", Input: calls[2].Input},
	}, got[0].DeferredCalls)

	release := make(chan struct{})
	var started []chan struct{}
	for range calls {
		ch := make(chan struct{})
		started = append(started, ch)
		f.Provider.Enqueue(branchfixture.Response{Text: "child done", Started: ch, Release: release})
	}
	f.Provider.Enqueue(branchfixture.Response{Text: "parent done"})
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	for _, ch := range started {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal("the deferred task calls didn't all start before any finished")
		}
	}
	close(release)
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) == 6 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	results := toolResults(t, f, sessionID)
	require.Len(t, results, 3)
	for i, id := range []string{"tool_local", "tool_local_2", "tool_local_3"} {
		require.Equal(t, id, results[i].ToolCallID, "results are written in call order")
		require.Contains(t, results[i].Content, "child done")
	}
}

func TestAResumeWhoseLeafMovedDropsTheDeferredCalls(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	drainDuring(t, f, sessionID, branchfixture.Response{ToolName: "task", ToolInput: taskInput("fixer", "fix it")})
	msgs, err := f.Messages.List(f.Context, sessionID)
	require.NoError(t, err)
	require.Equal(t, message.User, msgs[0].Role)
	require.NoError(t, f.Sessions.MoveLeaf(f.Context, sessionID, msgs[0].ID))

	requests := resumeAndSettle(t, f, sessionID, 2)

	require.NotContains(t, requests[1].Body, "You are fixer.", "the deferred call never runs")
	require.NotContains(t, requests[1].Body, "Anvil restarted for an update", "the turn doesn't continue")
	require.Empty(t, toolResults(t, f, sessionID))
	require.Empty(t, markers(t, f))
	after, err := f.Messages.List(f.Context, sessionID)
	require.NoError(t, err)
	for _, m := range after[len(msgs):] {
		require.NotEqual(t, msgs[len(msgs)-1].ID, m.ParentMessageID, "nothing forks the branch at the old leaf")
	}
}

func TestAResumeEndsTheTurnWhenTheReaskedPromptIsDenied(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithOrchestratorTools("write"))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	f.Provider.Enqueue(branchfixture.Response{ToolName: "write", ToolInput: `{"file_path":"out.txt","content":"hi\n"}`})
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "write it", agent.QueuedInput{Text: "write it"})
	require.NoError(t, err)
	first := waitForPrompt(t, f, "")
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	again := waitForPrompt(t, f, first.ID)
	require.True(t, f.Permissions.(permission.Answerer).Answer(again.ID, "", false, ""))
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) == 2 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	require.NotContains(t, f.Provider.Requests()[1].Body, "Anvil restarted for an update", "a denial ends the turn")
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 1)
	require.True(t, results[0].IsError)
	require.Contains(t, results[0].Content, "Permission denied")
}

func TestAResumeAnswersADeferredCallButEndsTheTurnASiblingStopped(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithOrchestratorTools("write", "view"),
		branchfixture.WithPreToolUseHook(config.HookConfig{Matcher: "^view$", Command: `echo '{"halt":true,"reason":"stop here"}'`}))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	f.Provider.Enqueue(branchfixture.Response{Tools: []branchfixture.ToolUse{
		{Name: "view", Input: `{"file_path":"a.txt"}`},
		{Name: "write", Input: `{"file_path":"out.txt","content":"hi\n"}`},
	}})
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "go", agent.QueuedInput{Text: "go"})
	require.NoError(t, err)
	first := waitForPrompt(t, f, "")
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting, "the deferred call keeps a marker")
	require.NoError(t, <-drained)
	require.Len(t, markers(t, f), 1)

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	again := waitForPrompt(t, f, first.ID)
	require.True(t, f.Permissions.(permission.Answerer).Answer(again.ID, "", true, ""))
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) == 2 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	require.NotContains(t, f.Provider.Requests()[1].Body, "Anvil restarted for an update")
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 2)
	require.Equal(t, "tool_local_2", results[1].ToolCallID)
	require.False(t, results[1].IsError, results[1].Content)
}

func TestAForegroundChildCancelledAtTheDeadlineDefersItsParentsCall(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	childStarted := make(chan struct{})
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "task", ToolInput: taskInput("fixer", "fix it")},
		branchfixture.Response{Text: "never sent", Started: childStarted, Release: make(chan struct{})},
	)
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "go", agent.QueuedInput{Text: "go"})
	require.NoError(t, err)
	<-childStarted
	drained := startDrain(t, f, sessionID, 50*time.Millisecond)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	require.Empty(t, toolResults(t, f, sessionID), "the task call isn't answered as interrupted")

	f.Provider.Enqueue(branchfixture.Response{Text: "fixed it"}, branchfixture.Response{Text: "parent done"})
	requests := resumeAndSettle(t, f, sessionID, 5)

	require.Contains(t, requests[2].Body, "You are fixer.")
	require.Contains(t, requests[2].Body, "Anvil restarted for an update")
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 1)
	require.Contains(t, results[0].Content, "fixed it")
	require.Empty(t, markers(t, f))
}

func TestATurnStoppedWithDeferredCallsNamesThemInItsEnd(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)

	end := drainDuring(t, f, sessionID, branchfixture.Response{Tools: []branchfixture.ToolUse{
		{Name: "task", Input: taskInput("fixer", "one")},
		{Name: "task", Input: taskInput("fixer", "two")},
	}})

	require.Equal(t, []string{"tool_local", "tool_local_2"}, end.DeferredToolCallIDs)
}

func TestAResumeDueToCompactRunsItsDeferredCallsBeforeCompacting(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	drainDuring(t, f, sessionID, branchfixture.Response{ToolName: "task", ToolInput: taskInput("fixer", "fix it")})
	store := restart.NewStore(f.Queries)
	got := markers(t, f)
	require.Len(t, got, 1)
	require.NoError(t, store.DeleteMarker(f.Context, got[0].ID))
	due := got[0]
	due.DueToCompact = true
	require.NoError(t, store.SaveMarker(f.Context, due))

	f.Provider.Enqueue(
		branchfixture.Response{Text: "fixed it"},
		branchfixture.Response{Text: "the summary"},
		branchfixture.Response{Text: "parent done"},
	)
	requests := resumeAndSettle(t, f, sessionID, 5)

	require.Contains(t, requests[1].Body, "You are fixer.", "the deferred call runs first")
	require.Contains(t, requests[2].Body, "fixed it", "the compaction sees the deferred call's result")
	require.NotContains(t, requests[2].Body, "Anvil restarted for an update")
	require.Contains(t, requests[3].Body, "Anvil restarted for an update")
	require.Contains(t, requests[3].Body, "the summary", "the resumed turn starts from the summary")
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 1)
	require.Equal(t, "tool_local", results[0].ToolCallID)
	require.Contains(t, results[0].Content, "fixed it")
	require.Empty(t, markers(t, f))
}

func TestAResumeDueToCompactWhoseLeafMovedNeitherCompactsNorContinues(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	drainDuring(t, f, sessionID, branchfixture.Response{ToolName: "task", ToolInput: taskInput("fixer", "fix it")})
	store := restart.NewStore(f.Queries)
	got := markers(t, f)
	require.Len(t, got, 1)
	require.NoError(t, store.DeleteMarker(f.Context, got[0].ID))
	due := got[0]
	due.DueToCompact = true
	require.NoError(t, store.SaveMarker(f.Context, due))
	msgs, err := f.Messages.List(f.Context, sessionID)
	require.NoError(t, err)
	require.NoError(t, f.Sessions.MoveLeaf(f.Context, sessionID, msgs[0].ID))

	requests := resumeAndSettle(t, f, sessionID, 2)

	require.NotContains(t, requests[1].Body, "You are fixer.", "the deferred call never runs")
	require.NotContains(t, requests[1].Body, "briefing a teammate", "nothing compacts")
	require.NotContains(t, requests[1].Body, "Anvil restarted for an update", "the turn doesn't continue")
	require.Empty(t, toolResults(t, f, sessionID))
}

func TestAResumeDueToCompactCompactsButEndsTheTurnASiblingStopped(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithOrchestratorTools("write", "view"),
		branchfixture.WithPreToolUseHook(config.HookConfig{Matcher: "^view$", Command: `echo '{"halt":true,"reason":"stop here"}'`}))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	f.Provider.Enqueue(branchfixture.Response{Tools: []branchfixture.ToolUse{
		{Name: "view", Input: `{"file_path":"a.txt"}`},
		{Name: "write", Input: `{"file_path":"out.txt","content":"hi\n"}`},
	}})
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "go", agent.QueuedInput{Text: "go"})
	require.NoError(t, err)
	first := waitForPrompt(t, f, "")
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	store := restart.NewStore(f.Queries)
	got := markers(t, f)
	require.Len(t, got, 1)
	require.NoError(t, store.DeleteMarker(f.Context, got[0].ID))
	due := got[0]
	due.DueToCompact = true
	require.NoError(t, store.SaveMarker(f.Context, due))

	f.Provider.Enqueue(branchfixture.Response{Text: "the summary"})
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	again := waitForPrompt(t, f, first.ID)
	require.True(t, f.Permissions.(permission.Answerer).Answer(again.ID, "", true, ""))
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) == 3 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	requests := f.Provider.Requests()
	require.Contains(t, requests[1].Body, "briefing a teammate", "the session still compacts")
	require.NotContains(t, requests[2].Body, "Anvil restarted for an update", "the sibling's stop ends the turn")
	require.Len(t, toolResults(t, f, sessionID), 2)
}

func TestASessionListsItsDeferredCallsUntilItsResumeStarts(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	drainDuring(t, f, sessionID, branchfixture.Response{Tools: []branchfixture.ToolUse{
		{Name: "task", Input: taskInput("fixer", "one")},
		{Name: "task", Input: taskInput("fixer", "two")},
	}})

	require.Equal(t, []string{"tool_local", "tool_local_2"}, f.Coordinator.DeferredToolCalls(sessionID))

	f.Provider.Enqueue(branchfixture.Response{Text: "one done"}, branchfixture.Response{Text: "two done"}, branchfixture.Response{Text: "parent done"})
	resumeAndSettle(t, f, sessionID, 5)
	require.Empty(t, f.Coordinator.DeferredToolCalls(sessionID))
}

func TestAResumeKeepsItsMarkerUntilItsDeferredCallsAreAnswered(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithOrchestratorTools("write"))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	f.Provider.Enqueue(branchfixture.Response{ToolName: "write", ToolInput: `{"file_path":"out.txt","content":"hi\n"}`})
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "write it", agent.QueuedInput{Text: "write it"})
	require.NoError(t, err)
	first := waitForPrompt(t, f, "")
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	continued, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{Text: "written", Started: continued, Release: release})

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	again := waitForPrompt(t, f, first.ID)

	kept := markers(t, f)
	require.Len(t, kept, 1, "a crash while the prompt waits leaves the marker for the next attempt")
	require.Equal(t, 1, kept[0].Attempts)
	require.True(t, f.Permissions.(permission.Answerer).Answer(again.ID, "", true, ""))
	<-continued
	require.Empty(t, markers(t, f), "once the turn continues, its marker is spent")
	close(release)
	require.Eventually(t, func() bool { return !f.Coordinator.IsSessionBusy(sessionID) }, 10*time.Second, 5*time.Millisecond)
}

func callMarkers(t *testing.T, f *branchfixture.Fixture) []restart.Marker {
	t.Helper()
	var out []restart.Marker
	for _, m := range markers(t, f) {
		if m.CallID != "" {
			out = append(out, m)
		}
	}
	return out
}

func TestAResumedChildKeepsItsMarkerThroughASecondDrainWhileItsPromptWaits(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "task", ToolInput: taskInput("fixer", "fix it")},
		branchfixture.Response{ToolName: "bash", ToolInput: `{"command":"touch made.txt","description":"make it"}`},
	)
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "go", agent.QueuedInput{Text: "go"})
	require.NoError(t, err)
	first := waitForPrompt(t, f, "")
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	require.Len(t, callMarkers(t, f), 1)

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	second := waitForPrompt(t, f, first.ID)
	require.Len(t, callMarkers(t, f), 1, "the child's marker stays until its deferred call is answered")
	drained = startDrain(t, f, sessionID, 2*time.Minute)
	require.NoError(t, <-drained)
	require.Len(t, callMarkers(t, f), 1, "a second drain leaves the child's marker for the next resume")

	f.Provider.Enqueue(branchfixture.Response{Text: "made it"}, branchfixture.Response{Text: "parent done"})
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	third := waitForPrompt(t, f, second.ID)
	require.True(t, f.Permissions.(permission.Answerer).Answer(third.ID, "", true, ""))
	require.Eventually(t, func() bool {
		results := toolResults(t, f, sessionID)
		return len(results) == 1 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	results := toolResults(t, f, sessionID)
	require.False(t, results[0].IsError, results[0].Content)
	require.Contains(t, results[0].Content, "made it")
	require.FileExists(t, filepath.Join(f.Config.WorkingDir(), "made.txt"))
	require.Empty(t, callMarkers(t, f))
}

func TestATaskCallDeferredAgainRunsItsHooksOnce(t *testing.T) {
	hookLog := filepath.Join(t.TempDir(), "hook.log")
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"),
		branchfixture.WithPreToolUseHook(config.HookConfig{Matcher: "^task$", Command: "echo ran >> " + hookLog}))
	sessionID := newParent(t, f)
	drainDuring(t, f, sessionID, branchfixture.Response{ToolName: "task", ToolInput: taskInput("fixer", "fix it")})

	f.Provider.Enqueue(branchfixture.Response{ToolName: "bash", ToolInput: `{"command":"touch made.txt","description":"make it"}`})
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	first := waitForPrompt(t, f, "")
	require.NoError(t, <-startDrain(t, f, sessionID, 2*time.Minute))

	f.Provider.Enqueue(branchfixture.Response{Text: "made it"}, branchfixture.Response{Text: "parent done"})
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	again := waitForPrompt(t, f, first.ID)
	require.True(t, f.Permissions.(permission.Answerer).Answer(again.ID, "", true, ""))
	require.Eventually(t, func() bool {
		return len(toolResults(t, f, sessionID)) == 1 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	require.Contains(t, toolResults(t, f, sessionID)[0].Content, "made it")
	ran, err := os.ReadFile(hookLog)
	require.NoError(t, err)
	require.Equal(t, "ran\n", string(ran))
}

func TestADrainThatCantSaveAMarkerResumesTheTurnInPlaceWithItsDeferredCalls(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithAgents("fixer"))
	sessionID := newParent(t, f)
	input := taskInput("fixer", "fix it")
	// A build that ran an earlier version of the restart migration left
	// the table without the columns the marker insert names.
	_, err := f.Conn.ExecContext(f.Context, "ALTER TABLE resume_markers DROP COLUMN close_lead")
	require.NoError(t, err)
	ends := observeTurnEnds(f)
	started, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{ToolName: "task", ToolInput: input, Started: started, Release: release})
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "go", agent.QueuedInput{Text: "go"})
	require.NoError(t, err)
	<-started

	drained := startDrain(t, f, sessionID, 2*time.Minute)
	close(release)

	end := ends.wait(t, ticket.TurnID)
	require.ErrorIs(t, end.Err, agent.ErrRestarting, "the turn stops for the restart rather than failing")
	err = <-drained
	require.ErrorContains(t, err, "couldn't save the resume markers of 1 stopped turns")
	require.ErrorContains(t, err, "close_lead")
	require.Empty(t, toolResults(t, f, sessionID), "the deferred call waits for the resume")

	f.Provider.Enqueue(branchfixture.Response{Text: "fixed it"}, branchfixture.Response{Text: "parent done"}, branchfixture.Response{Text: "queued done"})
	require.Error(t, f.Coordinator.ResumeAfterRestart(f.Context), "listing the table's markers still fails")
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) >= 4 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	requests := f.Provider.Requests()
	require.Contains(t, requests[1].Body, "You are fixer.")
	require.Contains(t, requests[2].Body, "Anvil restarted for an update")
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 1)
	require.Equal(t, "tool_local", results[0].ToolCallID)
	require.Contains(t, results[0].Content, "fixed it")
}

func TestAnyToolCallMadeDuringTheDrainRunsAfterTheResume(t *testing.T) {
	hookLog := filepath.Join(t.TempDir(), "hook.log")
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithOrchestratorTools("write"),
		branchfixture.WithPreToolUseHook(config.HookConfig{Matcher: "^write$", Command: "echo ran >> " + hookLog}))
	sessionID := newParent(t, f)
	input := `{"file_path":"out.txt","content":"hi\n"}`

	drainDuring(t, f, sessionID, branchfixture.Response{ToolName: "write", ToolInput: input})

	got := markers(t, f)
	require.Len(t, got, 1)
	require.Equal(t, []restart.DeferredCall{{ToolCallID: "tool_local", ToolName: "write", Input: input}}, got[0].DeferredCalls, "nothing ran, not even its hooks")
	require.NoFileExists(t, hookLog)
	require.NoFileExists(t, filepath.Join(f.Config.WorkingDir(), "out.txt"))
	require.Empty(t, toolResults(t, f, sessionID))

	f.Provider.Enqueue(branchfixture.Response{Text: "written"})
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))
	prompt := waitForPrompt(t, f, "")
	require.Equal(t, "tool_local", prompt.ToolCallID)
	require.True(t, f.Permissions.(permission.Answerer).Answer(prompt.ID, "", true, ""))
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) == 3 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)

	ran, err := os.ReadFile(hookLog)
	require.NoError(t, err)
	require.Equal(t, "ran\n", string(ran), "the hooks run once, after the resume")
	written, err := os.ReadFile(filepath.Join(f.Config.WorkingDir(), "out.txt"))
	require.NoError(t, err)
	require.Equal(t, "hi\n", string(written))
	results := toolResults(t, f, sessionID)
	require.Len(t, results, 1)
	require.Equal(t, "tool_local", results[0].ToolCallID)
	require.False(t, results[0].IsError, results[0].Content)
	require.Empty(t, markers(t, f))
}
