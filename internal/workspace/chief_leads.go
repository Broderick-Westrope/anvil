package workspace

import (
	"context"
	"errors"

	"github.com/Broderick-Westrope/anvil/internal/agent"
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
}

// ChiefLeads returns chiefSessionID's unclosed leads with their state: a
// lead whose call this process is running is working before its row says
// so, and a running row no live process owns is interrupted.
func (w *AppWorkspace) ChiefLeads(ctx context.Context, chiefSessionID string) ([]ChiefLead, error) {
	if w.app.AgentCoordinator == nil {
		return nil, errors.New("agent coordinator not initialized")
	}
	leads, err := w.app.Sessions.ChiefLeads(ctx, chiefSessionID, false)
	if err != nil {
		return nil, err
	}
	rows := make([]ChiefLead, 0, len(leads))
	for _, l := range leads {
		state, since := l.State(w.app.AgentCoordinator.SubagentRunning(l.SessionID), w.app.AgentCoordinator.CallOwnedElsewhere)
		rows = append(rows, ChiefLead{ChiefLead: l, Display: state, StateSince: since})
	}
	return rows, nil
}
