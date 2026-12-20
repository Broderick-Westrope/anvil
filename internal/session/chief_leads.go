package session

import (
	"cmp"
	"context"
	"fmt"

	"github.com/Broderick-Westrope/anvil/internal/db"
)

// ChiefLead is a lead with what the chief window and lead_list show of it.
type ChiefLead struct {
	SessionID, Handle, Title string
	// Label is the text the chief gave the lead, or its Title for a lead
	// from before labels.
	Label string
	// Command is the slash command the lead was started on, or "", with
	// its raw Arguments.
	Command, Arguments string
	Interactive        bool
	// LastCallID and LastCallState are the lead's latest task call, ""
	// when it has none; Running is whether its row says it's running.
	LastCallID    string
	LastCallState SubagentCallState
	Running       bool
	// LastCallInstanceID, LastCallPid and LastCallStartToken name the
	// process that owns the latest call's row.
	LastCallInstanceID string
	LastCallPid        int
	LastCallStartToken int64
	// LastCallResult is the notice the latest call stored when it
	// completed or failed, up to 16 KiB; "" otherwise.
	LastCallResult string
	// The times are Unix milliseconds, 0 until set. FinishedAt is the
	// latest call's end.
	CreatedAt, LastCallStartedAt, FinishedAt, ViewedAt, ClosedAt int64
	Cost                                                         float64
	// LeafMessageID is the lead session's leaf.
	LeafMessageID string
	// Questions are the lead's open and proposed questions, oldest first.
	Questions []LeadQuestion
}

// stateSince is when the lead entered its current state, in Unix
// milliseconds: its latest call's end or start, or when it was created.
func (l ChiefLead) stateSince() int64 {
	return cmp.Or(l.FinishedAt, l.LastCallStartedAt, l.CreatedAt)
}

// EndSeen reports whether the user viewed the lead after its latest call
// ended, or no call has. FinishedAt comes from seconds, so the call may
// have ended as late as the end of that second.
func (l ChiefLead) EndSeen() bool {
	return l.FinishedAt == 0 || l.ViewedAt >= l.FinishedAt+999
}

// LeadState is where a lead stands, from its latest call.
type LeadState string

const (
	LeadWorking     LeadState = "working"
	LeadError       LeadState = "error"
	LeadDone        LeadState = "done"
	LeadInterrupted LeadState = "interrupted"
	LeadIdle        LeadState = "idle"
	LeadClosed      LeadState = "closed"
)

// State is where l stands, and since when in Unix milliseconds.
// runningHere is whether this process runs a call in the lead, which
// counts before the call's row says so. ownedElsewhere reports whether
// another live process owns a running row; a running row no live process
// owns is interrupted.
func (l ChiefLead) State(runningHere bool, ownedElsewhere func(instanceID string, pid int, token int64) bool) (LeadState, int64) {
	switch {
	case runningHere:
		return LeadWorking, l.LastCallStartedAt
	case l.ClosedAt != 0:
		return LeadClosed, l.ClosedAt
	case l.RunningElsewhere(ownedElsewhere):
		return LeadWorking, l.LastCallStartedAt
	case l.Running, l.LastCallState == SubagentCallInterrupted:
		return LeadInterrupted, l.stateSince()
	case l.LastCallState == SubagentCallCompleted:
		return LeadDone, l.stateSince()
	case l.LastCallState == SubagentCallFailed:
		return LeadError, l.stateSince()
	}
	return LeadIdle, l.stateSince()
}

// RunningElsewhere reports whether l's row is running and another live
// process, by ownedElsewhere, owns the call.
func (l ChiefLead) RunningElsewhere(ownedElsewhere func(instanceID string, pid int, token int64) bool) bool {
	return l.Running && ownedElsewhere(l.LastCallInstanceID, l.LastCallPid, l.LastCallStartToken)
}

func (s *service) ChiefLeads(ctx context.Context, chiefID string, includeClosed bool) ([]ChiefLead, error) {
	rows, err := s.q.ListChiefLeads(ctx, db.ListChiefLeadsParams{ChiefSessionID: chiefID, IncludeClosed: boolInt(includeClosed)})
	if err != nil {
		return nil, fmt.Errorf("list leads of %s: %w", chiefID, err)
	}
	var leads []ChiefLead
	byID := map[string]int{}
	for _, row := range rows {
		lead := ChiefLead{
			SessionID: row.SessionID, Handle: row.Handle, Title: row.Title, Label: row.Label,
			Command: row.Command, Arguments: row.Arguments, Interactive: row.Interactive == 1,
			LastCallID: row.LastCallID, LastCallState: SubagentCallState(row.LastCallState),
			LastCallInstanceID: row.LastCallInstanceID, LastCallPid: int(row.LastCallPid), LastCallStartToken: row.LastCallStartToken,
			CreatedAt: row.CreatedAt, LastCallStartedAt: row.LastCallStartedAt, FinishedAt: row.FinishedAt,
			ViewedAt: row.ViewedAt.Int64, ClosedAt: row.ClosedAt.Int64, Cost: row.Cost, LeafMessageID: row.LeafMessageID,
			LastCallResult: row.LastCallResult,
		}
		lead.Running = lead.LastCallState == SubagentCallRunning
		byID[lead.SessionID] = len(leads)
		leads = append(leads, lead)
	}
	questions, err := s.ListOpenQuestions(ctx, chiefID)
	if err != nil {
		return nil, err
	}
	for _, q := range questions {
		if i, ok := byID[q.LeadSessionID]; ok {
			leads[i].Questions = append(leads[i].Questions, q)
		}
	}
	return leads, nil
}
