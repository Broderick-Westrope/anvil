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
}

// ClientSteerer steers a running subagent for an anvil serve client, which
// gets the text back if the call never reads it.
type ClientSteerer interface {
	SteerSubagentFrom(childSessionID, text string, interrupt bool, client string) error
}

// leadMessageClient marks a steer lead.message sent: undelivered, it goes
// to the lead's chief, like a message to a stopped lead, rather than back
// to a client that may not be watching.
const leadMessageClient = "\x00lead.message"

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
		// A refused resume, such as a close racing another, unwraps to
		// its sentinel.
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
	switch err := c.SteerSubagentFrom(leadSessionID, text, interrupt, leadMessageClient); {
	case err == nil:
		return LeadMessage{Delivered: LeadMessageSteer}, nil
	case !errors.Is(err, errSteerRejected):
		return LeadMessage{}, err
	}
	// Stopped, or building its result: the chief resumes leads.
	turnID, err := c.forwardToChief(ctx, c.chiefID(), lead.Handle, text)
	if err != nil {
		return LeadMessage{}, err
	}
	return LeadMessage{Delivered: LeadMessageToChief, TurnID: turnID}, nil
}

// forwardToChief queues text for chiefID about its lead handle, as the
// TUI does with a message to a stopped lead.
func (c *coordinator) forwardToChief(ctx context.Context, chiefID, handle, text string) (string, error) {
	prompt := "About " + handle + ": " + text
	ticket, err := c.SubmitInput(context.WithoutCancel(ctx), chiefID, prompt, QueuedInput{Text: prompt})
	if err != nil {
		slog.Warn("Failed to forward a message about a lead to the chief", "lead", handle, "error", err)
		return "", err
	}
	return ticket.TurnID, nil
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
