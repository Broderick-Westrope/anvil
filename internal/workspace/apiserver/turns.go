package apiserver

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type turns struct {
	s *Server

	mu   sync.Mutex
	busy map[string]api.SessionBusy
}

func newTurns(s *Server) *turns { return &turns{s: s, busy: map[string]api.SessionBusy{}} }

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
	if ev.Started {
		t.s.rec.record(api.EventTurnStarted, api.ClassOrdered, scope, key, api.TurnStarted{SessionID: ev.SessionID, TurnID: ev.TurnID, Resumes: ev.Resumes})
		t.update(ev.SessionID, func(b *api.SessionBusy) {
			b.TurnID = ev.TurnID
			b.Resumes = ev.Resumes
			// The resume runs the deferred calls first.
			b.DeferredToolCallIDs = nil
		})
		return
	}
	t.update(ev.SessionID, func(b *api.SessionBusy) {
		if b.TurnID == ev.TurnID {
			b.TurnID = ""
			b.Resumes = ""
		}
		if len(ev.DeferredToolCallIDs) > 0 {
			b.DeferredToolCallIDs = ev.DeferredToolCallIDs
		}
	})
	if ev.Dropped {
		t.s.rec.record(api.EventQueueItemDropped, api.ClassOrdered, scope, key,
			api.QueueItemDropped{SessionID: ev.SessionID, TurnID: ev.TurnID, Reason: ev.Reason})
		return
	}
	finished := api.TurnFinished{SessionID: ev.SessionID, TurnID: ev.TurnID, Outcome: outcome(ev.Err)}
	if ev.Err != nil && finished.Outcome != api.OutcomeRestarting {
		wire := apiconv.Error(ev.Err)
		finished.Error = wire.Message
		finished.Reason = wire.Reason
	}
	t.s.rec.record(api.EventTurnFinished, api.ClassOrdered, scope, key, finished)
}

func outcome(err error) string {
	switch {
	case err == nil:
		return api.OutcomeDone
	case errors.Is(err, agent.ErrRestarting):
		return api.OutcomeRestarting
	case errors.Is(err, context.Canceled):
		return api.OutcomeCancelled
	default:
		return api.OutcomeFailed
	}
}

func (t *turns) setBusy(sessionID string, busy bool) {
	t.update(sessionID, func(b *api.SessionBusy) { b.Busy = busy })
}

func (t *turns) step(sessionID, messageID string, running bool) {
	t.update(sessionID, func(b *api.SessionBusy) {
		switch {
		case running:
			b.RunningStepMessageID = messageID
		case b.RunningStepMessageID == messageID:
			b.RunningStepMessageID = ""
		}
	})
}

func (t *turns) update(sessionID string, change func(*api.SessionBusy)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	prev := t.busy[sessionID]
	next := prev
	next.SessionID = sessionID
	change(&next)
	if reflect.DeepEqual(prev, next) {
		return
	}
	if !next.Busy && next.TurnID == "" && next.RunningStepMessageID == "" && len(next.DeferredToolCallIDs) == 0 {
		delete(t.busy, sessionID)
	} else {
		t.busy[sessionID] = next
	}
	t.s.rec.record(api.EventSessionBusy, api.ClassState, api.SessionScope(sessionID), "busy:"+sessionID, next)
}

func (t *turns) busyState(sessionID string) api.SessionBusy {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.busy[sessionID]
	b.SessionID = sessionID
	return b
}

func (t *turns) busyStates() []api.SessionBusy {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []api.SessionBusy{}
	for _, b := range t.busy {
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b api.SessionBusy) int { return strings.Compare(a.SessionID, b.SessionID) })
	return out
}
