package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

// maxNoticesPerMessage bounds how many events one notice carries; the
// rest stay pending for the next step.
const maxNoticesPerMessage = 5

// maxConsecutiveWakes bounds how many wake runs a session gets without
// user input or a completed child result, so a chatty job can't keep an
// unattended agent busy.
const maxConsecutiveWakes = 3

// maxExemptWakes bounds the wakes for failed background results with no
// completed one between them, and the wakes for any after a cancel. They
// get past maxConsecutiveWakes and the cancel, so a parent restarting a
// failing child, or that keeps starting children from its wakes after
// Esc, soon stops. A completed sibling refills it, so a child that keeps
// failing beside ones that complete isn't stopped.
const maxExemptWakes = 3

// deliverNotices claims up to five pending notices for the session that
// the branch ending at parentID may receive, background subagent results
// and lead questions first, persists them as one job_event message after
// parentID, and marks them delivered, as noticeRouter.store does. The
// notice ends with closing, if any. It returns nil when nothing
// was delivered, and otherwise the waking notices it delivered.
func (a *sessionAgent) deliverNotices(ctx context.Context, sessionID, parentID, closing string) (*message.Message, []jobevents.ChildResult, error) {
	if a.jobEvents == nil || !a.jobEvents.HasNotices(sessionID) {
		return nil, nil, nil
	}
	router := a.noticeRouter()
	branch, err := router.startsAt(ctx, sessionID, parentID)
	if err != nil {
		return nil, nil, fmt.Errorf("find where background notices started: %w", err)
	}
	results, events, remaining := a.jobEvents.ClaimNotices(sessionID, maxNoticesPerMessage, branch.deliverable)
	if len(results) == 0 && len(events) == 0 {
		return nil, nil, nil
	}
	stored, err := router.store(ctx, sessionID, parentID, false, results, events, func(delivered []jobevents.ChildResult) []message.ContentPart {
		if len(delivered) == 0 && len(events) == 0 {
			return nil
		}
		return noticeParts(jobevents.Notice{Remaining: remaining, Closing: closing}, nil, delivered, events, branch.start, time.Now())
	})
	if err != nil {
		return nil, nil, err
	}
	if stored.msg == nil {
		return nil, nil, nil
	}
	askedRunOf(ctx).delivered(stored.delivered, len(events) > 0)
	if slices.ContainsFunc(stored.delivered, func(r jobevents.ChildResult) bool { return r.Wake == jobevents.WakeFree }) {
		a.refillWakes(sessionID)
	}
	if len(stored.questions) > 0 && a.onQuestionsChanged != nil {
		a.onQuestionsChanged(ctx, stored.questions)
	}
	var woke []jobevents.ChildResult
	for _, r := range stored.delivered {
		if r.Wake != jobevents.WakeNever {
			woke = append(woke, r)
		}
	}
	return stored.msg, woke, nil
}

func (a *sessionAgent) trackJob(ctx context.Context, sessionID, assistantID string, result message.ToolResult, toolMsgID string) {
	if a.jobEvents == nil || result.IsError {
		return
	}
	a.observeJobResult(result.Name, result.Metadata)
	a.recordJobStart(ctx, sessionID, assistantID, result, toolMsgID)
}

// recordJobStart records toolMsgID, the message holding a successful tool
// result, as where the job its call started began: a background task call,
// or a bash command left running as a job. A notice then reaches only the
// branches whose path holds it. Without a start, the notice goes to
// whichever branch is current.
func (a *sessionAgent) recordJobStart(ctx context.Context, sessionID, assistantID string, result message.ToolResult, toolMsgID string) {
	var err error
	switch result.Name {
	case TaskToolName:
		// A foreground call has no background row, so this does nothing.
		err = a.sessions.SetSubagentCallStart(ctx, sessionID, session.AgentToolSessionID(assistantID, result.ToolCallID), toolMsgID)
	case tools.BashToolName:
		// A command that finished in the foreground has no ShellID, which
		// records nothing.
		var meta tools.BashResponseMetadata
		if err := json.Unmarshal([]byte(result.Metadata), &meta); err != nil {
			slog.Debug("Failed to decode bash metadata; its job has no start", "error", err)
			return
		}
		err = a.sessions.SetBackgroundJobStart(ctx, sessionID, meta.ShellID, toolMsgID)
	}
	if err != nil {
		slog.Warn("Failed to record where a background job started; its notice goes to the current branch", "error", err)
	}
}

// wakeClosing is the line that ends each notice a chief's wake delivers,
// at its start or joining it mid-run: the reminder of its wake rule. Other
// turns and sessions get nothing.
func (t *turn) wakeClosing() string {
	if t.call.wake && t.a.leadWakeBudget {
		return jobevents.ChiefWakeClosing
	}
	return ""
}

// refillWakes resets the session's wake budgets after a completed child
// result reached it, by a wake or at a step: the caps bound runs of wakes
// without progress. A cancel's budget is left alone, and so are the
// chief's, which only user input refills.
func (a *sessionAgent) refillWakes(sessionID string) {
	if a.leadWakeBudget {
		return
	}
	unlock := a.lockDispatch(sessionID)
	defer unlock()
	if suppressed, _ := a.wakeSuppressed.Get(sessionID); suppressed {
		return
	}
	a.exemptWakes.Del(sessionID)
	a.wakeCounts.Del(sessionID)
}

// observeJobResult records job facts that a persisted, successful tool
// result showed the agent, so their notifications are not repeated.
func (a *sessionAgent) observeJobResult(toolName, metadata string) {
	if metadata == "" {
		return
	}
	switch toolName {
	case tools.JobOutputToolName:
		var meta tools.JobOutputResponseMetadata
		if err := json.Unmarshal([]byte(metadata), &meta); err != nil {
			slog.Debug("Failed to decode job_output metadata", "error", err)
			return
		}
		if meta.ShellID == "" {
			return
		}
		if meta.Done {
			a.jobEvents.Observe(meta.ShellID, jobevents.KindCompleted, 0)
		}
		if meta.EndReason == string(shell.WaitMatched) && meta.WatchGen > 0 {
			a.jobEvents.Observe(meta.ShellID, jobevents.KindMatched, meta.WatchGen)
		}
	case tools.JobKillToolName:
		var meta tools.JobKillResponseMetadata
		if err := json.Unmarshal([]byte(metadata), &meta); err != nil {
			slog.Debug("Failed to decode job_kill metadata", "error", err)
			return
		}
		if meta.Exited && meta.ShellID != "" {
			a.jobEvents.Observe(meta.ShellID, jobevents.KindCompleted, 0)
		}
	}
}
