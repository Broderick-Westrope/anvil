package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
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

// deliverNotices claims up to five pending notices for the session,
// background subagent results first, persists them as one job_event
// message after parentID, and marks them delivered. A child result is
// delivered only if its subagent_calls row wins the claim in the same
// transaction, so no two processes, and no restart, deliver it twice;
// one another process delivered is dropped. On failure everything
// claimed is released for a later step. It returns nil when nothing was
// delivered.
func (a *sessionAgent) deliverNotices(ctx context.Context, sessionID, parentID string) (*message.Message, error) {
	if a.jobEvents == nil {
		return nil, nil
	}
	results, events, remaining := a.jobEvents.ClaimNotices(sessionID, maxNoticesPerMessage)
	if len(results) == 0 && len(events) == 0 {
		return nil, nil
	}
	eventIDs := make([]string, 0, len(events))
	for _, e := range events {
		eventIDs = append(eventIDs, e.ID)
	}
	callIDs := make([]string, 0, len(results))
	for _, r := range results {
		callIDs = append(callIDs, r.CallID)
	}
	progress := false

	msg, err := a.messages.CreateClaimed(ctx, sessionID, message.CreateMessageParams{
		Role:            message.User,
		MessageType:     message.MessageTypeJobEvent,
		ParentMessageID: parentID,
	}, func(ctx context.Context, tx *sql.Tx) ([]message.ContentPart, error) {
		won, err := a.sessions.ClaimSubagentNotices(ctx, tx, callIDs, time.Now())
		if err != nil {
			return nil, err
		}
		delivered := slices.DeleteFunc(slices.Clone(results), func(r jobevents.ChildResult) bool {
			return !slices.Contains(won, r.CallID)
		})
		progress = slices.ContainsFunc(delivered, func(r jobevents.ChildResult) bool { return r.Wake == jobevents.WakeFree })
		if len(delivered) == 0 && len(events) == 0 {
			return nil, nil
		}
		return []message.ContentPart{message.TextContent{Text: jobevents.FormatNotice(delivered, events, remaining, time.Now())}}, nil
	})
	if errors.Is(err, message.ErrNothingClaimed) {
		// Another process delivered every result claimed.
		a.jobEvents.SettleChildResults(callIDs)
		return nil, nil
	}
	if err != nil {
		a.jobEvents.ReleaseChildResults(callIDs)
		a.jobEvents.Release(eventIDs)
		return nil, fmt.Errorf("failed to create job event message: %w", err)
	}
	a.jobEvents.SettleChildResults(callIDs)
	a.jobEvents.MarkDelivered(eventIDs)
	if progress {
		a.refillWakes(sessionID)
	}
	return &msg, nil
}

// refillWakes resets the session's wake budgets after a completed child
// result reached it, by a wake or at a step: the caps bound runs of wakes
// without progress. A cancel's budget is left alone.
func (a *sessionAgent) refillWakes(sessionID string) {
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
