package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

const jobInventoryLabelLength = 80

// childJobs is what becomes of a child's background jobs when its run
// ends.
type childJobs int

const (
	handJobsToParent childJobs = iota
	// keepJobs leaves a lead's background call's jobs for settleLeadJobs,
	// once the call has an end state.
	keepJobs
	killJobs
)

// leadJobs sets how a lead's background call, from params, leaves its
// jobs: a close kills them, anything else settles them at its end.
func leadJobs(child *childSession, params subAgentParams) {
	if params.AgentType == config.AgentLead && child.Jobs == handJobsToParent {
		child.Jobs = keepJobs
	}
}

// handOffSubagentJobs transfers a finished subagent's deliberate jobs
// to its parent and kills its incidental ones. Kills run concurrently
// outside the manager lock because each may take the full grace
// period. Killed jobs' events are dropped and handed jobs' events
// follow the new owner; store may be nil. It returns an inventory for
// the parent, or "" if the subagent had no jobs.
func handOffSubagentJobs(mgr *shell.BackgroundShellManager, store *jobevents.Store, childID, parentID string) string {
	handed, outcomes := settleSubagentJobs(mgr, store, childID, parentID)
	now := time.Now()
	handedEntries := make([]string, 0, len(handed))
	for _, job := range handed {
		state := fmt.Sprintf("running, %s", shell.FormatRuntime(shell.JobRuntime(job, now)))
		switch {
		case job.ExitedOnItsOwn():
			state = "completed, " + shell.JobOutcome(job)
		case job.Done:
			state = shell.JobOutcome(job)
		}
		handedEntries = append(handedEntries, fmt.Sprintf("%s %s (%s)", job.ID, shell.JobLabel(job, jobInventoryLabelLength), state))
	}

	return jobsBlock(handedEntries, outcomes, "")
}

func jobsBlock(handed, killed []string, waiting string) string {
	if len(handed) == 0 && len(killed) == 0 && waiting == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(jobevents.JobsBlockOpen + "\n")
	if len(handed) > 0 {
		b.WriteString(jobevents.JobsHanded + strings.Join(handed, "; ") + "\n")
	}
	if len(killed) > 0 {
		b.WriteString(jobevents.JobsKilled + strings.Join(killed, "; ") + "\n")
	}
	if waiting != "" {
		b.WriteString(jobevents.JobsWaiting + waiting + "\n")
	}
	b.WriteString(jobevents.JobsBlockClose)
	return b.String()
}

// settleLeadJobs keeps a lead's deliberate jobs only after a completed
// call, so they wake it; after any other end nothing would, so they go to
// its chief as any subagent's do. It returns the jobs block for the
// chief and whether the lead waits.
func (c *coordinator) settleLeadJobs(ctx context.Context, leadID, chiefID string, state session.SubagentCallState) (block string, waits bool) {
	mgr := shell.GetBackgroundShellManager()
	if state != session.SubagentCallCompleted {
		return handOffSubagentJobs(mgr, c.jobEvents, leadID, chiefID), false
	}
	kept, killed := settleSubagentJobs(mgr, c.jobEvents, leadID, leadID)
	waiting := c.waitingLine(ctx, leadID, kept)
	return jobsBlock(nil, killed, waiting), waiting != ""
}

func (c *coordinator) waitingLine(ctx context.Context, leadID string, kept []shell.JobInfo) string {
	var running []string
	for _, job := range kept {
		if !job.Done {
			running = append(running, fmt.Sprintf("%s (%s)", job.ID, shell.JobLabel(job, jobInventoryLabelLength)))
		}
	}
	if len(running) > 0 {
		return strings.Join(running, ", ") + waitingTail
	}
	if c.jobEvents == nil {
		return ""
	}
	deliverable, err := c.DeliverableNotices(context.WithoutCancel(ctx), leadID)
	switch {
	case err != nil:
		slog.Warn("Failed to find which job notices a lead's branch may receive", "lead", leadID, "error", err)
	case c.jobEvents.HasPending(leadID, deliverable):
		return "a job that ended after its last step; the lead reports once woken to read it."
	}
	return ""
}

const waitingTail = "; the lead reports once one ends or matches a watch it set, which wakes it."

func settleSubagentJobs(mgr *shell.BackgroundShellManager, store *jobevents.Store, childID, toID string) (kept []shell.JobInfo, killed []string) {
	handed, toKill := mgr.Transfer(childID, toID)
	if store != nil {
		// Drop before killing so the kills' completion events are
		// discarded on creation.
		store.DropJobs(toKill)
		if toID != childID {
			handedIDs := make([]string, 0, len(handed))
			for _, job := range handed {
				handedIDs = append(handedIDs, job.ID)
			}
			store.Reassign(handedIDs, toID)
		}
	}

	slices.SortFunc(handed, func(a, b shell.JobInfo) int { return cmp.Compare(a.ID, b.ID) })
	return handed, killEach(mgr, toKill)
}

// killedWithClose opens what killLeadJobs reports.
const killedWithClose = "Its background jobs were killed with the close: "

func killLeadJobs(mgr *shell.BackgroundShellManager, store *jobevents.Store, leadID string) string {
	var ids []string
	for _, job := range mgr.ListBySession(leadID) {
		if !job.Done {
			ids = append(ids, job.ID)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	if store != nil {
		store.DropJobs(ids)
	}
	slices.Sort(ids)
	return killedWithClose + strings.Join(killEach(mgr, ids), "; ") + "."
}

func killEach(mgr *shell.BackgroundShellManager, ids []string) []string {
	outcomes := make([]string, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			outcome := "exited"
			if err := mgr.Kill(id); errors.Is(err, shell.ErrKillTimeout) {
				outcome = "abandoned"
			}
			outcomes[i] = fmt.Sprintf("%s (%s)", id, outcome)
		})
	}
	wg.Wait()
	return outcomes
}

// appendBackgroundJobsSection adds a deterministic list of running jobs
// to a compaction summary so they survive context loss without relying
// on the model to mention them.
func appendBackgroundJobsSection(summary string, jobs []shell.JobInfo, now time.Time) string {
	var b strings.Builder
	for _, job := range jobs {
		if job.Done {
			continue
		}
		fmt.Fprintf(&b, "- %s %s (running %s)\n", job.ID, shell.JobLabel(job, jobInventoryLabelLength), shell.FormatRuntime(shell.JobRuntime(job, now)))
	}
	if b.Len() == 0 {
		return summary
	}
	return summary + "\n\n## Background jobs\n\nThese background jobs are still running. Use job_output, job_kill, or job_list with their IDs.\n" + strings.TrimRight(b.String(), "\n")
}

// appendBackgroundTasksSection adds a deterministic list of the session's
// running background subagents to a compaction summary, so a compacted
// parent still knows what it launched and expects their notices.
func appendBackgroundTasksSection(summary string, tasks []BackgroundTask, now time.Time) string {
	if len(tasks) == 0 {
		return summary
	}
	var b strings.Builder
	for _, task := range tasks {
		fmt.Fprintf(&b, "\n- %s%s (running %s)", task.Handle, jobevents.SubagentLabel(task.AgentType, task.Description), shell.FormatRuntime(now.Sub(task.StartedAt)))
	}
	return summary + "\n\n## Background subagents\n\nThese subagents are still running in the background. Their results arrive as notices on their own; send one a follow-up with `task` and `resume`." + b.String()
}

const waitingLabelLength = 60

// LeadWaitingOn says what the lead in leadSessionID waits on: the jobs it
// owns that still run in this process, as "job: <label>" or "jobs:
// <label>; <label>", or "" when none runs.
func LeadWaitingOn(leadSessionID string) string {
	var labels []string
	for _, job := range shell.GetBackgroundShellManager().ListBySession(leadSessionID) {
		if !job.Done {
			labels = append(labels, shell.JobLabel(job, waitingLabelLength))
		}
	}
	switch len(labels) {
	case 0:
		return ""
	case 1:
		return "job: " + labels[0]
	}
	return "jobs: " + strings.Join(labels, "; ")
}
