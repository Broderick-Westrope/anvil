package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

const LeadCloseToolName = "lead_close"

const leadCloseDescription = "Close a lead whose work is done: it is resumed in the background with a close prompt to record and commit what's worth keeping, and is marked closed if that call completes without asking anything; any background jobs it still runs are killed as the close starts. Returns at once; when the lead closes, the result arrives as a notice at your next turn without waking you, and a close that fails or stays open for a question wakes you. Refused while the lead runs or has open or proposed questions. A closed lead drops out of lead_list and can't be resumed."

type leadCloseParams struct {
	Handle string `json:"handle" description:"The lead's handle"`
}

func (c *coordinator) leadCloseTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(LeadCloseToolName, leadCloseDescription,
		func(ctx context.Context, params leadCloseParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			sub, err := c.closableLead(ctx, strings.TrimPrefix(params.Handle, "@"))
			if err != nil {
				return refusalAsText(err)
			}
			resp, err := refusedAsText(c.startLeadClose(ctx, sub, call.ID))
			if err != nil || resp.IsError {
				return resp, err
			}
			resp.Content = fmt.Sprintf("Closing lead %s: it was resumed in the background with the close prompt, and is marked closed if that call completes without asking anything. Its result arrives as a notice.\n\n%s", sub.Handle, resp.Content)
			return resp, nil
		})
}

func (c *coordinator) startLeadClose(ctx context.Context, sub session.Subagent, toolCallID string) (fantasy.ToolResponse, error) {
	sess, err := c.sessions.Get(ctx, sub.SessionID)
	if err != nil {
		return fantasy.ToolResponse{}, err
	}
	last, err := c.sessions.LastQuestionID(ctx, sub.SessionID)
	if err != nil {
		return fantasy.ToolResponse{}, err
	}
	resp, err := c.resumeSubagent(ctx, config.AgentOrchestrator, chiefDepth, TaskParams{
		Prompt: c.cfg.Config().Options.ChiefClosePrompt(), Resume: sub.Handle, Description: sess.Title, RunInBackground: true,
	}, resumeOptions{closeLead: true, lastQuestion: last}, fantasy.ToolCall{ID: toolCallID})
	if err == nil && !resp.IsError {
		if killed := killLeadJobs(shell.GetBackgroundShellManager(), c.jobEvents, sub.SessionID); killed != "" {
			resp.Content = killed + "\n\n" + resp.Content
		}
	}
	return resp, err
}

// closableLead looks up the chief's lead handle, or refuses with a
// *toolRefusal saying why lead_close won't close it.
func (c *coordinator) closableLead(ctx context.Context, handle string) (session.Subagent, error) {
	chiefID := tools.GetSessionFromContext(ctx)
	noLead := &toolRefusal{text: fmt.Sprintf("You have no lead %q; lead_list shows your leads.", handle), kind: ErrLeadNotFound}
	sub, err := c.sessions.GetSubagentByHandle(ctx, chiefID, handle)
	if errors.Is(err, sql.ErrNoRows) {
		return sub, noLead
	}
	if err != nil {
		return sub, err
	}
	lead, ok, err := c.sessions.GetLead(ctx, sub.SessionID)
	switch {
	case err != nil:
		return sub, err
	case !ok:
		return sub, noLead
	case lead.ClosedAt != 0:
		return sub, &toolRefusal{text: fmt.Sprintf("Lead %s is already closed.", handle), kind: ErrLeadClosed}
	case c.SubagentRunning(sub.SessionID):
		return sub, &toolRefusal{text: fmt.Sprintf("Lead %s is running; close it once its result arrives.", handle), kind: ErrLeadRunning}
	}
	var elsewhere *resumeRefused
	if errors.As(c.runningElsewhere(ctx, sub.SessionID, handle), &elsewhere) {
		return sub, &toolRefusal{text: elsewhere.text, kind: ErrRunningElsewhere}
	}
	open, err := c.sessions.ListOpenQuestions(ctx, chiefID)
	if err != nil {
		return sub, err
	}
	var waiting []string
	for _, q := range open {
		if q.LeadSessionID == sub.SessionID {
			waiting = append(waiting, fmt.Sprintf("q%d (%s)", q.ID, q.State))
		}
	}
	if len(waiting) > 0 {
		return sub, &toolRefusal{text: fmt.Sprintf("Lead %s has questions waiting: %s. Answer or dismiss them before closing it.", handle, strings.Join(waiting, ", ")), kind: ErrLeadOpenQuestions}
	}
	return sub, nil
}

// endCallRow records how the background call callID ended, as
// EndBackgroundSubagentCall does. A lead_close call also closes its lead
// in the same write when it completed and no question keeps the lead
// open, and its notice says which. It returns the notice it stored.
func (c *coordinator) endCallRow(ctx context.Context, callID string, end callEnd) (bool, string, error) {
	if !end.closeLead {
		won, err := c.sessions.EndBackgroundSubagentCall(ctx, callID, c.instanceID, end.state, end.notice)
		return won, end.notice, err
	}
	stored := end.notice
	won, err := c.sessions.EndLeadCloseCall(ctx, callID, c.instanceID, end.state, end.lastQuestion, func(closed bool, blocking []int64) string {
		stored = end.notice + "\n\n  " + closeOutcome(end.handle, end.state, closed, blocking)
		return stored
	}, time.Now())
	return won, stored, err
}

// closeOutcome is the line a lead_close notice ends with.
func closeOutcome(handle string, state session.SubagentCallState, closed bool, blocking []int64) string {
	switch {
	case closed:
		return fmt.Sprintf("Lead %s is closed.", handle)
	case len(blocking) > 0:
		ids := make([]string, len(blocking))
		for i, id := range blocking {
			ids[i] = fmt.Sprintf("q%d", id)
		}
		return fmt.Sprintf("Lead %s stays open: questions %s came up during the close or are still open. Close it again once they're settled.", handle, strings.Join(ids, ", "))
	case state == session.SubagentCallFailed:
		return fmt.Sprintf("Lead %s stays open: the close failed.", handle)
	}
	return fmt.Sprintf("Lead %s stays open: the close was %s.", handle, state)
}

// endWake says whether a background call's notice wakes its idle parent,
// and whether it's aside: a closed lead's, whose work is finished, so the
// parent won't act on it.
// A lead_close that closed its lead ends silently, whatever it recorded:
// the chief has nothing to act on, so the notice waits for its next turn
// rather than costing a wake. A close that failed or left the lead open
// for a question wakes the chief as any result does.
// A lead waiting on its own jobs hasn't reported yet: its jobs wake it,
// and the chief hears its next report.
func (c *coordinator) endWake(ctx context.Context, end callEnd) (wake jobevents.Wake, aside bool) {
	if end.waiting {
		return jobevents.WakeNever, false
	}
	// Only a lead_close call that completed closes a lead, and a closed
	// lead runs nothing else, so a closed lead is the whole test.
	lead, _, err := c.sessions.GetLead(context.WithoutCancel(ctx), end.childID)
	if err != nil || lead.ClosedAt == 0 {
		return stateWake(end.state), false
	}
	slog.Info("Lead closed; its notice waits for the chief's next turn", "lead", end.handle)
	return jobevents.WakeNever, true
}
