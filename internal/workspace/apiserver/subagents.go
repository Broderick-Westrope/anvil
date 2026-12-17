package apiserver

import (
	"context"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type (
	childRef struct {
		ChildSessionID string `json:"child_session_id"`
	}
	subagentSteerParams struct {
		ChildSessionID string `json:"child_session_id"`
		Text           string `json:"text"`
		Interrupt      bool   `json:"interrupt"`
	}
	steerRef struct {
		ChildSessionID string `json:"child_session_id"`
		ID             string `json:"id"`
	}
	cancelledResult struct {
		Cancelled bool `json:"cancelled"`
	}
)

func (s *Server) subagentMethods() map[string]method {
	return map[string]method{
		"subagent.steer":           {fn: handle(s.subagentSteer), mutates: true},
		"subagent.cancel":          {fn: handle(s.subagentCancel), mutates: true},
		"subagent_call.get":        {fn: handle(s.subagentCallGet), agentAllowed: true},
		"subagent.steer_remove":    {fn: handle(s.subagentSteerRemove), mutates: true},
		"subagent.steer_take_back": {fn: handle(s.subagentSteerTakeBack), mutates: true},
	}
}

func (s *Server) subagentSteer(_ context.Context, call *callContext, p subagentSteerParams) (empty, error) {
	steerer, err := s.steerer(call)
	if err != nil {
		return empty{}, err
	}
	return empty{}, steerer.SteerSubagentFrom(p.ChildSessionID, p.Text, p.Interrupt, call.client)
}

// steerer returns the coordinator's steer calls for call's client: a steer
// belongs to the client that sent it, which alone may take it back.
func (s *Server) steerer(call *callContext) (agent.ClientSteerer, error) {
	if call.client == "" {
		return nil, &api.Error{Reason: api.ReasonBadRequest, Message: "steers need a client ID: a steer belongs to its sender"}
	}
	steerer, ok := s.app.AgentCoordinator.(agent.ClientSteerer)
	if !ok {
		return nil, &api.Error{Reason: api.ReasonNotImplemented, Message: "this coordinator can't steer for a client"}
	}
	return steerer, nil
}

func (s *Server) subagentCancel(_ context.Context, _ *callContext, p childRef) (cancelledResult, error) {
	return cancelledResult{Cancelled: s.ws.AgentCancelSubagent(p.ChildSessionID)}, nil
}

func (s *Server) subagentCallGet(ctx context.Context, _ *callContext, p idRef) (api.StoredSubagentCall, error) {
	call, err := s.ws.GetSubagentCall(ctx, p.ID)
	if err != nil {
		return api.StoredSubagentCall{}, err
	}
	return apiconv.StoredSubagentCall(call), nil
}

func (s *Server) subagentSteerRemove(_ context.Context, call *callContext, p steerRef) (empty, error) {
	steerer, err := s.steerer(call)
	if err != nil {
		return empty{}, err
	}
	return empty{}, steerer.RemoveSubagentSteerFrom(p.ChildSessionID, p.ID, call.client)
}

func (s *Server) subagentSteerTakeBack(_ context.Context, call *callContext, p steerRef) (textResult, error) {
	steerer, err := s.steerer(call)
	if err != nil {
		return textResult{}, err
	}
	text, err := steerer.TakeBackSubagentSteerFrom(p.ChildSessionID, p.ID, call.client)
	if err != nil {
		return textResult{}, err
	}
	return textResult{Text: text}, nil
}
