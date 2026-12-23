package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

func (f *leadQuestionFixture) resumeLead(t *testing.T, prompt string) jobevents.ChildResult {
	t.Helper()
	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	resp := runChiefTask(t, task, f.chief.ID, chiefTaskParams{Prompt: prompt, Resume: f.handle})
	require.False(t, resp.IsError, resp.Content)
	notice := queuedResult(t, f.store, f.chief.ID)
	f.eventuallyIdle(t)
	return notice
}

func TestALeadKeepsTheJobsStillRunningWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	watcher := startTestJob(t, f.leadID, "sleep 30", shell.OriginExplicit)
	incidental := startTestJob(t, f.leadID, "sleep 30", shell.OriginAuto)

	notice := f.resumeLead(t, "watch the PR")

	requireJobOwner(t, watcher, f.leadID)
	requireJobGone(t, incidental)
	require.Contains(t, notice.Text, jobevents.JobsKilled+incidental+" (exited)")
	require.NotContains(t, notice.Text, jobevents.JobsHanded)
	require.Contains(t, notice.Text, jobevents.JobsWaiting+watcher+" (sleep 30)")
	require.Equal(t, jobevents.WakeNever, notice.Wake, "a waiting lead hasn't reported, so the chief isn't woken")
	require.False(t, notice.Aside, "the chief may still act on what it says")
	require.Equal(t, "job: sleep 30", LeadWaitingOn(f.leadID))
	list := runTool(t, f.chiefLeadTool(t, LeadListToolName), f.chief.ID, map[string]any{})
	require.Contains(t, list.Content, ": waiting on job: sleep 30 for ")
}

func TestALeadWithNoJobLeftReportsAsBefore(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	startCompletedTestJob(t, f.leadID, shell.OriginExplicit)

	notice := f.resumeLead(t, "run the tests")

	require.NotContains(t, notice.Text, jobevents.JobsWaiting)
	require.Equal(t, jobevents.WakeFree, notice.Wake)
	require.Empty(t, LeadWaitingOn(f.leadID))
}

func (f *leadQuestionFixture) jobEnded(jobID, tail string) {
	f.owners.set(jobID, f.leadID)
	f.store.JobCompleted(shell.JobInfo{ID: jobID, SessionID: f.leadID, Command: "gh pr checks --watch", Done: true}, tail)
}

func (f *leadQuestionFixture) prompts() int {
	f.leadModel.mu.Lock()
	defer f.leadModel.mu.Unlock()
	return len(f.leadModel.prompts)
}

func TestALeadsEndedJobWakesTheLeadAndTheChiefHearsItsReport(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.jobEnded("job-1", "all checks passed")

	require.True(t, f.c.WakeLead(t.Context(), f.leadID))

	notice := queuedResult(t, f.store, f.chief.ID)
	f.eventuallyIdle(t)
	require.Equal(t, jobevents.WakeFree, notice.Wake, "the lead reported, so the chief is woken")
	require.Contains(t, notice.Text, "- Subagent "+f.handle)
	prompts := f.leadModel.allPrompts()
	require.Contains(t, prompts, leadJobWakePrompt)
	require.Contains(t, prompts, "all checks passed", "the job's notice reaches the lead")
	require.False(t, f.store.HasPending(f.leadID, nil))
	require.False(t, f.store.HasNotices(f.chief.ID), "the chief hears nothing but the report")
}

func TestALeadIsNotWokenForItsJob(t *testing.T) {
	t.Parallel()
	tests := map[string]func(t *testing.T, f *leadQuestionFixture){
		"with no job notice": func(*testing.T, *leadQuestionFixture) {},
		"once closed": func(t *testing.T, f *leadQuestionFixture) {
			f.closeLead(t)
			queuedResult(t, f.store, f.chief.ID)
			f.jobEnded("job-1", "done")
		},
		"after a human stopped it": func(t *testing.T, f *leadQuestionFixture) {
			_, err := f.env.conn.ExecContext(t.Context(), "UPDATE subagent_calls SET state = 'cancelled' WHERE session_id = ?", f.leadID)
			require.NoError(t, err)
			f.jobEnded("job-1", "done")
		},
		"during a restart's drain": func(_ *testing.T, f *leadQuestionFixture) {
			f.jobEnded("job-1", "done")
			f.c.admission.draining.Store(true)
		},
		"outside the chief's process": func(_ *testing.T, f *leadQuestionFixture) {
			f.jobEnded("job-1", "done")
			f.c.cfg.Overrides().ChiefSessionID = ""
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			setup(t, f)
			before := f.prompts()

			f.c.WakeLead(t.Context(), f.leadID)

			require.Never(t, func() bool { return f.prompts() != before || f.c.background.count() > 0 }, 50*time.Millisecond, time.Millisecond)
		})
	}
}

func TestWakeLeadLeavesOtherSessionsToTheWaker(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	require.False(t, f.c.WakeLead(t.Context(), f.chief.ID))
	require.False(t, f.c.WakeLead(t.Context(), "no-such-session"))
}

func TestALeadsJobWakesStopAfterTheBudgetAndTheChiefIsToldOnce(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	for i := range maxLeadJobWakes {
		f.jobEnded(fmt.Sprintf("job-%d", i), "not yet")
		require.True(t, f.c.WakeLead(t.Context(), f.leadID))
		queuedResult(t, f.store, f.chief.ID)
		f.eventuallyIdle(t)
	}
	before := f.prompts()

	f.jobEnded("job-spent", "not yet")
	f.c.WakeLead(t.Context(), f.leadID)
	f.c.WakeLead(t.Context(), f.leadID)

	told := queuedResult(t, f.store, f.chief.ID)
	require.Equal(t, jobevents.ResultUpdate, told.Kind)
	require.Equal(t, jobevents.WakeCapped, told.Wake)
	require.Contains(t, told.Text, fmt.Sprintf("its own background jobs woke it %d times in a row", maxLeadJobWakes))
	require.Equal(t, before, f.prompts())
	require.False(t, f.store.HasNotices(f.chief.ID), "told once")

	f.resumeLead(t, "carry on")
	require.False(t, f.store.HasPending(f.leadID, nil), "the chief's resume delivered the job's notice")
	f.jobEnded("job-after", "done")
	require.True(t, f.c.WakeLead(t.Context(), f.leadID))
	queuedResult(t, f.store, f.chief.ID)
}

func TestClosingALeadKillsItsJobs(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	watcher := startTestJob(t, f.leadID, "sleep 30", shell.OriginExplicit)

	got := f.closeLead(t)

	requireJobGone(t, watcher)
	require.Contains(t, got, "Its background jobs were killed with the close: "+watcher+" (exited).", "killed as the close starts")
	notice := queuedResult(t, f.store, f.chief.ID)
	require.NotContains(t, notice.Text, jobevents.JobsWaiting)
	require.Empty(t, LeadWaitingOn(f.leadID))
}

func TestALeadWhoseCallFailedHandsItsJobsToTheChief(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.leadModel.mu.Lock()
	f.leadModel.silent = true
	f.leadModel.mu.Unlock()
	watcher := startTestJob(t, f.leadID, "sleep 30", shell.OriginExplicit)

	notice := f.resumeLead(t, "watch the PR")

	requireJobOwner(t, watcher, f.chief.ID)
	require.Contains(t, notice.Text, jobevents.JobsHanded, "nothing would wake a failed lead, so its job goes to the chief")
	require.NotContains(t, notice.Text, jobevents.JobsWaiting)
	require.Empty(t, LeadWaitingOn(f.leadID))
}

func TestAJobThatEndsDuringTheLeadsLastStepKeepsTheChiefAsleepUntilTheLeadReports(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	started, release := f.leadModel.hold()
	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	resp := runChiefTask(t, task, f.chief.ID, chiefTaskParams{Prompt: "watch the PR", Resume: f.handle})
	require.False(t, resp.IsError, resp.Content)
	<-started
	f.jobEnded("job-late", "approved")
	release()

	notice := queuedResult(t, f.store, f.chief.ID)
	f.eventuallyIdle(t)
	require.Equal(t, jobevents.WakeNever, notice.Wake)
	require.Contains(t, notice.Text, jobevents.JobsWaiting+"a job that ended after its last step")

	require.True(t, f.c.WakeLead(t.Context(), f.leadID))
	report := queuedResult(t, f.store, f.chief.ID)
	require.Equal(t, jobevents.WakeFree, report.Wake)
	require.Contains(t, f.leadModel.allPrompts(), "approved")
}

func TestALeadsBashToolSaysToEndItsTurnWhileCIRuns(t *testing.T) {
	t.Parallel()
	bashDescription := func(built SessionAgent) string {
		for _, tool := range built.(*sessionAgent).tools.Copy() {
			if tool.Info().Name == tools.BashToolName {
				return tool.Info().Description
			}
		}
		t.Fatal("no bash tool")
		return ""
	}
	chief, _ := newReloadTestCoordinator(t, testEnv(t), asChief)
	chief.jobWakeEnabled = func() bool { return false }
	lead, err := chief.getOrBuildAgent(t.Context(), config.AgentLead, chiefDepth-1, "")
	require.NoError(t, err)
	plain, _ := newReloadTestCoordinator(t, testEnv(t))
	plain.jobWakeEnabled = func() bool { return false }
	orchestrator, err := plain.getOrBuildAgent(t.Context(), config.AgentOrchestrator, plain.rootDepth(), "")
	require.NoError(t, err)

	require.Contains(t, bashDescription(lead), "end your turn instead of waiting", "a lead's own jobs always wake it")
	require.Contains(t, bashDescription(orchestrator), "block on it with job_output wait=true", "others follow wake_on_event")
}

func TestALeadThatCantBeWokenForItsJobIsLeftToTheChief(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.c.background.close()
	f.jobEnded("job-1", "approved")

	require.True(t, f.c.WakeLead(t.Context(), f.leadID))

	told := queuedResult(t, f.store, f.chief.ID)
	require.Equal(t, jobevents.WakeCapped, told.Wake)
	require.Contains(t, told.Text, "Lead "+f.handle+"'s background job left it a notice, but Anvil didn't wake it (")

	for range 3 {
		f.c.WakeLead(t.Context(), f.leadID)
	}
	require.Never(t, func() bool { return f.store.HasNotices(f.chief.ID) }, 100*time.Millisecond, 5*time.Millisecond, "told once, not on every retry")
}

func TestARefusedCloseLeavesTheLeadsJobsRunning(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	watcher := startTestJob(t, f.leadID, "sleep 30", shell.OriginExplicit)
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "running", func(error) {})
	require.NoError(t, err)
	t.Cleanup(func() { f.c.leases.release(lease) })
	sub, err := f.env.sessions.GetSubagentByHandle(t.Context(), f.chief.ID, f.handle)
	require.NoError(t, err)
	ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, f.chief.ID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, "msg-close")

	_, err = f.c.startLeadClose(ctx, sub, "close-1")

	require.ErrorIs(t, err, ErrLeadRunning)
	requireJobOwner(t, watcher, f.leadID)
}

func TestAForegroundLeadCallHandsItsJobsOn(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.c.interactive = func() bool { return false }
	watcher := startTestJob(t, f.leadID, "sleep 30", shell.OriginExplicit)
	sub, err := f.env.sessions.GetSubagentByHandle(t.Context(), f.chief.ID, f.handle)
	require.NoError(t, err)
	agent, err := f.c.getOrBuildAgent(t.Context(), config.AgentLead, chiefDepth-1, "")
	require.NoError(t, err)

	resp, err := f.c.runSubAgent(t.Context(), subAgentParams{
		Agent: agent, AgentType: config.AgentLead, Depth: sub.Depth, SessionID: f.chief.ID,
		AgentMessageID: "msg-fg", ToolCallID: "call-fg", Prompt: "carry on", Resume: &sub,
	})

	require.NoError(t, err)
	require.Contains(t, resp.Content, jobevents.JobsHanded+watcher)
	requireJobOwner(t, watcher, f.chief.ID)
}

func TestAReleasedLeadAndAnEndedDrainAreCheckedAgain(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	checked := make(chan string, 10)
	f.c.onIdle = func(id string) { checked <- id }

	f.resumeLead(t, "carry on")
	require.Eventually(t, func() bool {
		select {
		case id := <-checked:
			return id == f.leadID
		default:
			return false
		}
	}, 5*time.Second, time.Millisecond, "a job notice that came during its last step is checked once the lead is free")

	f.c.endDrain()
	select {
	case id := <-checked:
		require.Empty(t, id, "an ended drain checks every session")
	case <-time.After(5 * time.Second):
		t.Fatal("an ended drain checked nothing")
	}
}

func TestALeadGetsFiveJobWakesInARow(t *testing.T) {
	t.Parallel()
	require.Equal(t, 5, maxLeadJobWakes)
}

func TestLeadWaitingOnNamesEveryRunningJob(t *testing.T) {
	t.Parallel()
	lead := "waiting-on-" + t.Name()
	require.Empty(t, LeadWaitingOn(lead))
	mgr := shell.GetBackgroundShellManager()
	for _, label := range []string{"watch the PR", strings.Repeat("x", waitingLabelLength+10)} {
		bs, err := mgr.Start(context.Background(), t.TempDir(), nil, "sleep 30", label)
		require.NoError(t, err)
		id, err := mgr.Publish(t.Context(), bs.ID(), shell.PublishOptions{SessionID: lead, Origin: shell.OriginExplicit})
		require.NoError(t, err)
		t.Cleanup(func() { _ = mgr.Kill(id) })
	}

	got := LeadWaitingOn(lead)

	require.True(t, strings.HasPrefix(got, "jobs: watch the PR; xxx"), got)
	require.Len(t, []rune(strings.TrimPrefix(got, "jobs: watch the PR; ")), waitingLabelLength)
}

func TestJobsBlock(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		handed, killed []string
		waiting        string
		want           string
	}{
		"nothing":      {want: ""},
		"handed only":  {handed: []string{"019 e2e (running, 1s)"}, want: "<background_jobs>\nHanded to you: 019 e2e (running, 1s)\n</background_jobs>"},
		"killed only":  {killed: []string{"020 (exited)"}, want: "<background_jobs>\nKilled: 020 (exited)\n</background_jobs>"},
		"waiting only": {waiting: "019 (watch)", want: "<background_jobs>\nWaiting on: 019 (watch)\n</background_jobs>"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, jobsBlock(tc.handed, tc.killed, tc.waiting))
		})
	}
}

func TestKillLeadJobsWorksWithoutAnEventStore(t *testing.T) {
	t.Parallel()
	lead := "kill-lead-" + t.Name()
	watcher := startTestJob(t, lead, "sleep 30", shell.OriginExplicit)

	got := killLeadJobs(shell.GetBackgroundShellManager(), nil, lead)

	require.Equal(t, "Its background jobs were killed with the close: "+watcher+" (exited).", got)
	requireJobGone(t, watcher)
	require.Empty(t, killLeadJobs(shell.GetBackgroundShellManager(), nil, lead))
}

func TestALeadsJobWakeBudget(t *testing.T) {
	t.Parallel()
	refunded := map[string]error{"a lead that was running": ErrLeadRunning, "a restart": fmt.Errorf("drain: %w", ErrRestarting)}
	for name, err := range refunded {
		t.Run(name+" gives its wake back", func(t *testing.T) {
			t.Parallel()
			var w leadJobWakes
			for range maxLeadJobWakes + 1 {
				require.Equal(t, jobWakeGo, w.take("lead"))
				require.Equal(t, jobWakeSkip, w.take("lead"), "one wake starts at a time")
				w.started("lead", err)
			}
		})
	}
	t.Run("wakes that started spend it, and the chief is told once", func(t *testing.T) {
		t.Parallel()
		var w leadJobWakes
		for range maxLeadJobWakes {
			require.Equal(t, jobWakeGo, w.take("lead"))
			w.started("lead", nil)
		}
		require.Equal(t, jobWakeSpent, w.take("lead"))
		require.Equal(t, jobWakeSkip, w.take("lead"))
		w.reset("lead")
		require.Equal(t, jobWakeGo, w.take("lead"), "a chief resume refills it")
	})
	t.Run("a failure the chief was told of stops wakes until a resume", func(t *testing.T) {
		t.Parallel()
		var w leadJobWakes
		require.Equal(t, jobWakeGo, w.take("lead"))
		w.started("lead", errors.New("no model"))
		require.Equal(t, jobWakeSkip, w.take("lead"))
		w.reset("lead")
		require.Equal(t, jobWakeGo, w.take("lead"))
	})
}

func TestAnotherBackgroundSubagentStillHandsItsJobsToItsParent(t *testing.T) {
	t.Parallel()
	c, _, parent, store := newBackgroundCoordinator(t)
	var job string
	agent := newMockAgent(testProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		job = startTestJob(t, call.SessionID, "sleep 30", shell.OriginExplicit)
		return agentResultWithText("started the watcher"), nil
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)

	notice := queuedResult(t, store, parent.ID)
	require.Contains(t, notice.Text, jobevents.JobsHanded+job)
	requireJobOwner(t, job, parent.ID)
}
