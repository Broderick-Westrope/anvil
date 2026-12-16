package apiserver

import (
	"context"
	"errors"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// turns submits prompts without blocking and records every turn's end.
type turns struct {
	s *Server
}

func newTurns(s *Server) *turns { return &turns{s: s} }

// submit admits a prompt and returns at once. The run continues under the
// instance's context, so the caller's connection may drop.
func (t *turns) submit(_ context.Context, sessionID, prompt string, input agent.QueuedInput) (api.TurnTicket, error) {
	c := t.s.app.AgentCoordinator
	if c == nil {
		return api.TurnTicket{}, errors.New("agent coordinator not initialized")
	}
	submitter, ok := c.(agent.TurnSubmitter)
	if !ok {
		return api.TurnTicket{}, &api.Error{Reason: api.ReasonNotImplemented, Message: "this coordinator can't submit turns without waiting"}
	}
	ticket, err := submitter.SubmitInput(t.s.ctx, sessionID, prompt, input)
	if err != nil {
		return api.TurnTicket{}, err
	}
	disposition := "started"
	if ticket.Queued {
		disposition = "queued"
	}
	return api.TurnTicket{TurnID: ticket.TurnID, Disposition: disposition}, nil
}

// observe records admission's report of a turn ending or a queued item
// leaving without running.
func (t *turns) observe(ev agent.TurnEvent) {
	scope := api.SessionScope(ev.SessionID)
	key := "turn:" + ev.TurnID
	if ev.Dropped {
		t.s.rec.record(api.EventQueueItemDropped, api.ClassOrdered, scope, key,
			api.QueueItemDropped{SessionID: ev.SessionID, TurnID: ev.TurnID, Reason: ev.Reason})
		return
	}
	finished := api.TurnFinished{SessionID: ev.SessionID, TurnID: ev.TurnID}
	if ev.Err != nil {
		wire := apiconv.Error(ev.Err)
		finished.Error = wire.Message
		finished.Reason = wire.Reason
	}
	t.s.rec.record(api.EventTurnFinished, api.ClassOrdered, scope, key, finished)
}
