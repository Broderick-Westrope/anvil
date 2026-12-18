package apiserver

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type (
	queueItemRef struct {
		SessionID string `json:"session_id"`
		ItemID    string `json:"item_id"`
	}
	queueMoveParams struct {
		SessionID string `json:"session_id"`
		ItemID    string `json:"item_id"`
		Delta     int    `json:"delta"`
	}
	queuePauseParams struct {
		SessionID string `json:"session_id"`
		Paused    bool   `json:"paused"`
	}
	holdRef struct {
		HoldID string `json:"hold_id"`
	}
	holdResult struct {
		HoldID string `json:"hold_id"`
	}
	queueEditResult struct {
		Input  api.QueuedInput `json:"input"`
		HoldID string          `json:"hold_id"`
	}
)

func (s *Server) queueMethods() map[string]method {
	human := func(fn func(context.Context, *callContext, json.RawMessage) (any, error)) method {
		return method{fn: fn, mutates: true}
	}
	return map[string]method{
		"queue.hold":    human(handle(s.queueHold)),
		"queue.release": human(handle(s.queueRelease)),
		"queue.remove":  human(handle(s.queueRemove)),
		"queue.edit":    human(handle(s.queueEdit)),
		"queue.move":    human(handle(s.queueMove)),
		"queue.pause":   human(handle(s.queuePause)),
		"queue.clear":   human(handle(s.queueClear)),
	}
}

// queueHold holds the session's queued prompts while the client shows
// them, as the queue dialog does, until released or the client goes quiet.
func (s *Server) queueHold(_ context.Context, call *callContext, p sessionRef) (holdResult, error) {
	s.ws.AgentSetQueueDialogOpen(p.SessionID, true)
	id := s.holds.add(call.client, func() { s.ws.AgentSetQueueDialogOpen(p.SessionID, false) })
	return holdResult{HoldID: id}, nil
}

func (s *Server) queueRelease(_ context.Context, call *callContext, p holdRef) (empty, error) {
	if !s.holds.releaseHold(call.client, p.HoldID) {
		return empty{}, &api.Error{Reason: api.ReasonNotFound, Message: "no hold " + p.HoldID + " for this client"}
	}
	return empty{}, nil
}

func (s *Server) queueRemove(_ context.Context, _ *callContext, p queueItemRef) (api.QueuedInput, error) {
	in, err := s.ws.AgentRemoveQueued(p.SessionID, p.ItemID)
	if err != nil {
		return api.QueuedInput{}, err
	}
	return apiconv.QueuedInput(in), nil
}

// queueEdit takes a queued prompt back to edit. The edit pauses the queue
// until the edited prompt is sent (with ends_edit) or the hold released.
func (s *Server) queueEdit(_ context.Context, call *callContext, p queueItemRef) (queueEditResult, error) {
	in, err := s.ws.AgentEditQueued(p.SessionID, p.ItemID)
	if err != nil {
		return queueEditResult{}, err
	}
	id := s.holds.add(call.client, func() { s.ws.AgentEndQueueEdit(p.SessionID) })
	return queueEditResult{Input: apiconv.QueuedInput(in), HoldID: id}, nil
}

func (s *Server) queueMove(_ context.Context, _ *callContext, p queueMoveParams) (empty, error) {
	return empty{}, s.ws.AgentMoveQueued(p.SessionID, p.ItemID, p.Delta)
}

func (s *Server) queuePause(_ context.Context, _ *callContext, p queuePauseParams) (empty, error) {
	s.ws.AgentSetQueuePaused(p.SessionID, p.Paused)
	return empty{}, nil
}

func (s *Server) queueClear(_ context.Context, _ *callContext, p sessionRef) (empty, error) {
	s.ws.AgentClearQueue(p.SessionID)
	return empty{}, nil
}

// janitor releases the holds of clients that went quiet without ever
// streaming, until the instance ends; a streaming client is forgotten
// when its last stream closes.
func (s *Server) janitor(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-ticker.C:
			for _, client := range s.clients.quietClients(s.quiet, now) {
				s.holds.releaseClient(client)
				s.forgetClient(client)
			}
		}
	}
}
