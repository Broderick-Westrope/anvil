package session

import (
	"cmp"
	"context"
	"fmt"
	"strings"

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
	// PrevCallState and PrevCallFinishedAt are the call before the
	// latest, "" and 0 when there is none. A close is itself a call, so on
	// a closed lead this is the last call of its work.
	PrevCallState      SubagentCallState
	PrevCallFinishedAt int64
	// LastCallResult is the notice the latest call stored when it
	// completed or failed, up to 16 KiB; "" otherwise.
	LastCallResult string
	// The times are Unix milliseconds, 0 until set. FinishedAt is the
	// latest call's end.
	CreatedAt, LastCallStartedAt, FinishedAt, ViewedAt, ClosedAt int64
	Cost                                                         float64
	// LastQuestionAt is when the lead last asked a question that reached
	// the user, in any state, in Unix milliseconds; 0 when it hasn't. One
	// the chief answered or dismissed itself never reached the user.
	LastQuestionAt int64
	// ClosedBy is who closed the lead, "" while it's open.
	ClosedBy LeadCloser
	// LeafMessageID is the lead session's leaf.
	LeafMessageID string
	// Questions are the lead's open and proposed questions, oldest first.
	Questions []LeadQuestion
	// Asked is what the user asked that led to the lead, nil when unknown.
	Asked *LeadAsked
	// WaitingOn says which of the lead's own jobs still run, such as "job:
	// gh pr checks --watch", or "" when none does. Jobs live in the process
	// that runs the lead, so it's never stored: whoever lists the leads
	// fills it in.
	WaitingOn string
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

// LastActivityAt is when the lead last did something the user would want
// to look at, in Unix milliseconds, 0 when it hasn't: its work ending or
// its latest question. The user's own actions don't count, so neither
// does a call the user stopped or any work of a lead the user closed. A
// close doesn't count either, so a lead seen once its work ended stays
// seen when the chief closes it.
func (l ChiefLead) LastActivityAt() int64 {
	return max(l.endActivity(), l.LastQuestionAt)
}

// Unseen reports whether the user hasn't viewed the lead since its
// LastActivityAt. A call's end comes from seconds, so as in EndSeen it
// counts as seen only once viewed after the end of that second.
func (l ChiefLead) Unseen() bool {
	end := l.endActivity()
	return end != 0 && l.ViewedAt < end+999 || l.ViewedAt < l.LastQuestionAt
}

// endActivity is when the lead's work last ended, unless the user caused
// it or it hasn't ended: its latest call's end, or on a closed lead, whose
// latest call is the close, the end of the call before. A lead waiting on
// its own jobs hasn't reported yet, so its call's end isn't activity.
func (l ChiefLead) endActivity() int64 {
	state, end := l.LastCallState, l.FinishedAt
	if l.ClosedAt != 0 {
		state, end = l.PrevCallState, l.PrevCallFinishedAt
	} else if l.WaitingOn != "" && state == SubagentCallCompleted {
		return 0
	}
	if state == SubagentCallCancelled || l.ClosedBy == LeadClosedByUser {
		return 0
	}
	return end
}

// LeadCloser is who closed a lead.
type LeadCloser string

const (
	LeadClosedByChief LeadCloser = "chief"
	LeadClosedByUser  LeadCloser = "user"
)

// UserCloseMessagePrefix starts the message ID of a close the user asked
// for, so the ID of its call, which is the closed lead's latest since a
// closed lead can't be resumed, says the user closed it.
const UserCloseMessagePrefix = "user-close-"

// closer is who closed a lead whose latest call is callID.
func closer(callID string) LeadCloser {
	if strings.HasPrefix(callID, UserCloseMessagePrefix) {
		return LeadClosedByUser
	}
	return LeadClosedByChief
}

// LeadState is where a lead stands, from its latest call.
type LeadState string

const (
	LeadWorking LeadState = "working"
	LeadError   LeadState = "error"
	LeadDone    LeadState = "done"
	// LeadWaiting is a lead whose latest call completed with its own jobs
	// still running, which wake it when they end.
	LeadWaiting     LeadState = "waiting"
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
	case l.LastCallState == SubagentCallCompleted && l.WaitingOn != "":
		return LeadWaiting, l.stateSince()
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
	return s.chiefLeads(ctx, chiefID, db.ListChiefLeadsParams{ChiefSessionID: chiefID, IncludeClosed: boolInt(includeClosed)})
}

func (s *service) ChiefLeadsClosedSince(ctx context.Context, chiefID string, closedSince int64) ([]ChiefLead, error) {
	return s.chiefLeads(ctx, chiefID, db.ListChiefLeadsParams{ChiefSessionID: chiefID, IncludeClosed: 1, ClosedSince: closedSince})
}

func (s *service) ChiefLeadsIn(ctx context.Context, chiefID string, sessionIDs []string) ([]ChiefLead, error) {
	var params []db.ListChiefLeadsParams
	for _, id := range sessionIDs {
		if id != "" {
			params = append(params, db.ListChiefLeadsParams{ChiefSessionID: chiefID, IncludeClosed: 1, SessionID: id})
		}
	}
	if len(params) == 0 {
		return nil, nil
	}
	return s.chiefLeads(ctx, chiefID, params...)
}

// chiefLeads lists chiefID's leads by each of params in turn, with their
// open questions.
func (s *service) chiefLeads(ctx context.Context, chiefID string, params ...db.ListChiefLeadsParams) ([]ChiefLead, error) {
	var rows []db.ListChiefLeadsRow
	for _, p := range params {
		got, err := s.q.ListChiefLeads(ctx, p)
		if err != nil {
			return nil, fmt.Errorf("list leads of %s: %w", chiefID, err)
		}
		rows = append(rows, got...)
	}
	var leads []ChiefLead
	byID := map[string]int{}
	for _, row := range rows {
		lead := ChiefLead{
			SessionID: row.SessionID, Handle: row.Handle, Title: row.Title, Label: row.Label,
			Command: row.Command, Arguments: row.Arguments, Interactive: row.Interactive == 1,
			LastCallID: row.LastCallID, LastCallState: SubagentCallState(row.LastCallState),
			LastCallInstanceID: row.LastCallInstanceID, LastCallPid: int(row.LastCallPid), LastCallStartToken: row.LastCallStartToken,
			PrevCallState: SubagentCallState(row.PrevCallState), PrevCallFinishedAt: row.PrevCallFinishedAt,
			CreatedAt: row.CreatedAt, LastCallStartedAt: row.LastCallStartedAt, FinishedAt: row.FinishedAt,
			ViewedAt: row.ViewedAt.Int64, ClosedAt: row.ClosedAt.Int64, Cost: row.Cost, LeafMessageID: row.LeafMessageID,
			LastCallResult: row.LastCallResult, LastQuestionAt: row.LastQuestionAt, Asked: decodeAsked(row.SessionID, row.Asked),
		}
		lead.Running = lead.LastCallState == SubagentCallRunning
		if lead.ClosedAt != 0 {
			lead.ClosedBy = closer(lead.LastCallID)
		}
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
