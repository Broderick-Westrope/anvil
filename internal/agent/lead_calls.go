package agent

import (
	"context"
	"errors"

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
}

// LeadMessageDelivery is where a message to a lead went.
type LeadMessageDelivery string

const (
	// LeadMessageSteer means the running lead got it as a steer.
	LeadMessageSteer LeadMessageDelivery = "steer"
	// LeadMessageToChief means the lead had stopped, so the chief got it
	// as a prompt about the lead, since the chief is who resumes leads.
	LeadMessageToChief LeadMessageDelivery = "chief"
)

// LeadMessage is what MessageLead did with a message.
type LeadMessage struct {
	Delivered LeadMessageDelivery
	// TurnID is the chief's turn for a message forwarded to it.
	TurnID string
}

// CloseLead does what the chief's lead_close tool does for the lead in
// leadSessionID, and returns the close's background call ID. It refuses
// with the tool's refusals as sentinels: ErrLeadNotFound, ErrLeadClosed,
// ErrLeadRunning, ErrRunningElsewhere and ErrLeadOpenQuestions, and with
// session.ErrChiefReadOnly outside the chief's process.
func (c *coordinator) CloseLead(ctx context.Context, leadSessionID string) (string, error) {
	lead, err := c.chiefLead(ctx, leadSessionID)
	if err != nil {
		return "", err
	}
	messageID := "user-close-" + uuid.NewString()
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

// MessageLead sends text to the lead in leadSessionID as the user typing
// in the lead does: a running lead gets it as a steer, and the chief gets
// it about a stopped lead, as "About @handle: text".
func (c *coordinator) MessageLead(ctx context.Context, leadSessionID, text string, interrupt bool) (LeadMessage, error) {
	lead, err := c.chiefLead(ctx, leadSessionID)
	if err != nil {
		return LeadMessage{}, err
	}
	if lead.ClosedAt != 0 {
		return LeadMessage{}, ErrLeadClosed
	}
	if c.SubagentRunning(leadSessionID) {
		if err := c.SteerSubagent(leadSessionID, text, interrupt); err != nil {
			return LeadMessage{}, err
		}
		return LeadMessage{Delivered: LeadMessageSteer}, nil
	}
	prompt := "About " + lead.Handle + ": " + text
	ticket, err := c.SubmitInput(ctx, c.chiefID(), prompt, QueuedInput{Text: prompt})
	if err != nil {
		return LeadMessage{}, err
	}
	return LeadMessage{Delivered: LeadMessageToChief, TurnID: ticket.TurnID}, nil
}

// chiefLead finds this chief's lead in leadSessionID, closed or not.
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
