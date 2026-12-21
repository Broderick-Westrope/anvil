package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

func (w *AppWorkspace) AnswerLeadQuestion(ctx context.Context, id int64, text string) (int64, error) {
	if w.app.AgentCoordinator == nil {
		return 0, errors.New("agent coordinator not initialized")
	}
	return w.app.AgentCoordinator.AnswerLeadQuestion(ctx, id, text)
}

func (w *AppWorkspace) AgentIsForegroundBusy() bool {
	if w.app.AgentCoordinator == nil {
		return false
	}
	return w.app.AgentCoordinator.IsForegroundBusy()
}

func (w *AppWorkspace) AgentSubagentQueuedMessages(childSessionID string) []agent.PendingSteer {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	return w.app.AgentCoordinator.SubagentQueuedMessages(childSessionID)
}

func (w *AppWorkspace) AgentRemoveSubagentSteer(childSessionID, id string) error {
	if w.app.AgentCoordinator == nil {
		return agent.ErrSteerDelivered
	}
	return w.app.AgentCoordinator.RemoveSubagentSteer(childSessionID, id)
}

func (w *AppWorkspace) AgentTakeBackSubagentSteer(childSessionID, id string) (string, error) {
	if w.app.AgentCoordinator == nil {
		return "", agent.ErrSteerDelivered
	}
	return w.app.AgentCoordinator.TakeBackSubagentSteer(childSessionID, id)
}

// ChiefLead is a lead as the chief window shows it: its stored row, and
// Display, where it stands, worked out once by session.ChiefLead.State.
type ChiefLead struct {
	session.ChiefLead
	Display session.LeadState
	// StateSince is when the lead entered Display, in Unix milliseconds.
	StateSince int64
	// CurrentTool is the tool a working lead is on, read from its leaf.
	CurrentTool string
	// CurrentToolDescription is the description the current call gave, such
	// as a bash call's "Build GUI binary".
	CurrentToolDescription string
	// RunsElsewhere is whether another live process runs its call.
	RunsElsewhere bool
}

// ChiefLeads returns chiefSessionID's unclosed leads with their state: a
// lead whose call this process is running is working before its row says
// so, and a running row no live process owns is interrupted.
func (w *AppWorkspace) ChiefLeads(ctx context.Context, chiefSessionID string) ([]ChiefLead, error) {
	return w.Leads(ctx, chiefSessionID, false, 0)
}

func (w *AppWorkspace) ChiefAsks(ctx context.Context, chiefSessionID string) ([]session.LeadQuestion, error) {
	return w.app.Sessions.ListChiefAsks(ctx, chiefSessionID)
}

// Leads is ChiefLeads with closed leads too when includeClosed, those
// closed at or after closedSince (Unix milliseconds).
func (w *AppWorkspace) Leads(ctx context.Context, chiefSessionID string, includeClosed bool, closedSince int64) ([]ChiefLead, error) {
	if w.app.AgentCoordinator == nil {
		return nil, errors.New("agent coordinator not initialized")
	}
	var leads []session.ChiefLead
	var err error
	if includeClosed {
		leads, err = w.app.Sessions.ChiefLeadsClosedSince(ctx, chiefSessionID, closedSince)
	} else {
		leads, err = w.app.Sessions.ChiefLeads(ctx, chiefSessionID, false)
	}
	if err != nil {
		return nil, err
	}
	return w.withState(ctx, leads), nil
}

// LeadsIn is Leads for only the leads among sessionIDs, open or closed.
func (w *AppWorkspace) LeadsIn(ctx context.Context, chiefSessionID string, sessionIDs []string) ([]ChiefLead, error) {
	if w.app.AgentCoordinator == nil {
		return nil, errors.New("agent coordinator not initialized")
	}
	leads, err := w.app.Sessions.ChiefLeadsIn(ctx, chiefSessionID, sessionIDs)
	if err != nil {
		return nil, err
	}
	return w.withState(ctx, leads), nil
}

// withState is leads with the state each shows in this process.
func (w *AppWorkspace) withState(ctx context.Context, leads []session.ChiefLead) []ChiefLead {
	c := w.app.AgentCoordinator
	rows := make([]ChiefLead, 0, len(leads))
	for _, l := range leads {
		l.WaitingOn = agent.LeadWaitingOn(l.SessionID)
		runningHere := c.SubagentRunning(l.SessionID)
		state, since := l.State(runningHere, c.CallOwnedElsewhere)
		if state != session.LeadWaiting {
			l.WaitingOn = ""
		}
		row := ChiefLead{
			ChiefLead: l, Display: state, StateSince: since,
			RunsElsewhere: !runningHere && l.RunningElsewhere(c.CallOwnedElsewhere),
		}
		if state == session.LeadWorking {
			row.CurrentTool, row.CurrentToolDescription = w.currentTool(ctx, l.LeafMessageID)
		}
		rows = append(rows, row)
	}
	return rows
}

func (w *AppWorkspace) AgentCallRunning(call session.SubagentCall) bool {
	if call.State != session.SubagentCallRunning || w.app.AgentCoordinator == nil {
		return false
	}
	c := w.app.AgentCoordinator
	return c.SubagentRunning(call.SessionID) || c.CallOwnedElsewhere(call.InstanceID, call.Pid, call.InstanceStartToken)
}

// currentTool is the tool a running session with leaf is on: the last tool
// call of its leaf, while that's an assistant message, since tool results
// arrive as the next message. Its description is the first non-empty line,
// clipped to maxToolDescription runes.
func (w *AppWorkspace) currentTool(ctx context.Context, leaf string) (name, description string) {
	if leaf == "" || w.app.Messages == nil {
		return "", ""
	}
	msg, err := w.app.Messages.Get(ctx, leaf)
	if err != nil || msg.Role != message.Assistant {
		return "", ""
	}
	calls := msg.ToolCalls()
	if len(calls) == 0 {
		return "", ""
	}
	call := calls[len(calls)-1]
	var input struct {
		Description string `json:"description"`
	}
	if json.Unmarshal([]byte(call.Input), &input) != nil {
		return call.Name, ""
	}
	for line := range strings.Lines(input.Description) {
		if line = strings.TrimSpace(line); line != "" {
			runes := []rune(line)
			return call.Name, string(runes[:min(len(runes), maxToolDescription)])
		}
	}
	return call.Name, ""
}

const maxToolDescription = 120

// MarkLeadViewed records that the user viewed the lead in sessionID now.
func (w *AppWorkspace) MarkLeadViewed(ctx context.Context, sessionID string) error {
	return w.app.Sessions.MarkLeadViewed(ctx, sessionID, time.Now())
}
