package agent

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// LeadCaller is the part of the coordinator that acts on the chief's leads
// for a client outside the chief's own turns, such as the anvil serve
// contract's lead calls.
type LeadCaller interface {
	CloseLead(ctx context.Context, leadSessionID string) (callID string, err error)
	MessageLead(ctx context.Context, leadSessionID, text string, interrupt bool) (LeadMessage, error)
	// AnswerChiefAsk sends text, the user's answer to the chief's ask id,
	// to the chief as a turn, marking the ask answered if it's still open,
	// and returns the turn's ID.
	AnswerChiefAsk(ctx context.Context, id int64, text string) (turnID string, err error)
	// DismissChiefAsk marks the chief's ask id dismissed, telling the
	// chief without waking it.
	DismissChiefAsk(ctx context.Context, id int64) error
}

// ClientSteerer steers a running subagent for an anvil serve client, which
// gets the text back if the call never reads it.
type ClientSteerer interface {
	SteerSubagentFrom(childSessionID, text string, interrupt bool, client string) error
	RemoveSubagentSteerFrom(childSessionID, id, client string) error
	TakeBackSubagentSteerFrom(childSessionID, id, client string) (string, error)
}

// LocalClient is the sender of a steer this process's own TUI sent, as
// opposed to an anvil serve client.
const LocalClient = ""

type LeadMessageDelivery string

const (
	LeadMessageSteer LeadMessageDelivery = "steer"
	// LeadMessageToChief means the lead had stopped, so the chief got it
	// as a prompt about the lead, since the chief is who resumes leads.
	LeadMessageToChief LeadMessageDelivery = "chief"
)

type LeadMessage struct {
	Delivered LeadMessageDelivery
	TurnID    string
}

func (c *coordinator) CloseLead(ctx context.Context, leadSessionID string) (string, error) {
	lead, err := c.chiefLead(ctx, leadSessionID)
	if err != nil {
		return "", err
	}
	messageID := session.UserCloseMessagePrefix + uuid.NewString()
	toolCallID := "close-" + uuid.NewString()
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, c.chiefID())
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, messageID)
	sub, err := c.closableLead(ctx, lead.Handle)
	if err != nil {
		return "", err
	}
	resp, err := c.startLeadClose(ctx, sub, toolCallID)
	if err != nil {
		return "", err
	}
	if resp.IsError {
		return "", errors.New(resp.Content)
	}
	return c.sessions.CreateAgentToolSessionID(messageID, toolCallID), nil
}

func (c *coordinator) MessageLead(ctx context.Context, leadSessionID, text string, interrupt bool) (LeadMessage, error) {
	lead, err := c.chiefLead(ctx, leadSessionID)
	if err != nil {
		return LeadMessage{}, err
	}
	if lead.ClosedAt != 0 {
		return LeadMessage{}, ErrLeadClosed
	}
	switch err := c.steerLead(leadSessionID, text, interrupt); {
	case err == nil:
		return LeadMessage{Delivered: LeadMessageSteer}, nil
	case !errors.Is(err, errSteerRejected):
		return LeadMessage{}, err
	}
	turnID, err := c.forwardToChief(ctx, c.chiefID(), leadSessionID, lead.Handle, text)
	if err != nil {
		return LeadMessage{}, err
	}
	return LeadMessage{Delivered: LeadMessageToChief, TurnID: turnID}, nil
}

// forwardToChief sends the chief text the user sent the lead in session
// leadID, which the lead won't read.
func (c *coordinator) forwardToChief(ctx context.Context, chiefID, leadID, handle, text string) (string, error) {
	prompt := "About " + handle + ": " + text
	ticket, err := c.SubmitInput(context.WithoutCancel(ctx), chiefID, prompt, QueuedInput{Text: prompt, about: leadID})
	if err != nil {
		slog.Warn("Failed to forward a message about a lead to the chief", "lead", handle, "error", err)
		return "", err
	}
	return ticket.TurnID, nil
}

func (c *coordinator) chiefLead(ctx context.Context, leadSessionID string) (session.ChiefLead, error) {
	if !c.chiefMode() {
		return session.ChiefLead{}, session.ErrChiefReadOnly
	}
	leads, err := c.sessions.ChiefLeads(ctx, c.chiefID(), true)
	if err != nil {
		return session.ChiefLead{}, err
	}
	for _, l := range leads {
		if l.SessionID == leadSessionID {
			return l, nil
		}
	}
	return session.ChiefLead{}, ErrLeadNotFound
}

// steerLead steers a running lead with a message lead.message sent, which
// goes to its chief if the lead never reads it.
func (c *coordinator) steerLead(leadSessionID, text string, interrupt bool) error {
	lease := c.leases.get(leadSessionID)
	if lease == nil {
		return errSteerRejected
	}
	return lease.steer(text, interrupt, steerSender{toChief: true})
}
