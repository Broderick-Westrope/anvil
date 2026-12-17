package apiserver

import (
	"context"
	"errors"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// listLeads returns chiefID's leads, as this process sees them.
func (s *Server) listLeads(ctx context.Context, chiefID string, includeClosed bool) ([]api.Lead, error) {
	rows, err := s.ws.Leads(ctx, chiefID, includeClosed)
	if err != nil {
		return nil, err
	}
	out := make([]api.Lead, 0, len(rows))
	for _, row := range rows {
		l := apiconv.Lead(chiefID, row)
		s.changes.attach(&l)
		out = append(out, l)
	}
	return out, nil
}

type (
	leadListParams struct {
		ChiefSessionID string `json:"chief_session_id"`
		IncludeClosed  bool   `json:"include_closed"`
	}
	leadMessageParams struct {
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
		Interrupt bool   `json:"interrupt"`
	}
	leadCloseResult struct {
		CallID string `json:"call_id"`
	}
	questionAnswerParams struct {
		ID   int64  `json:"id"`
		Text string `json:"text"`
	}
	questionAnswerResult struct {
		AnswerSentAt int64 `json:"answer_sent_at"`
	}
)

func (s *Server) leadMethods() map[string]method {
	return map[string]method{
		"lead.list":        {fn: handle(s.leadList), agentAllowed: true},
		"lead.mark_viewed": {fn: handle(s.leadMarkViewed), mutates: true},
		"lead.message":     {fn: handle(s.leadMessage), mutates: true},
		"lead.close":       {fn: handle(s.leadClose), mutates: true},
		"question.answer":  {fn: handle(s.questionAnswer), mutates: true},
		"question.list":    {fn: handle(s.questionList), agentAllowed: true},
		"usage.summary":    {fn: handle(s.usageSummary), agentAllowed: true},
	}
}

var errWrongEndpoint = &api.Error{Reason: api.ReasonWrongEndpoint, Message: "this process doesn't hold the lead's chief; send it to the endpoint whose chief_session_ids has it"}

// chief returns this process's chief, or refuses when chiefID names
// another, or it has none.
func (s *Server) chief(chiefID string) (string, error) {
	own := s.ws.ChiefSessionID()
	if own == "" || chiefID != "" && chiefID != own {
		return "", errWrongEndpoint
	}
	return own, nil
}

// leadCaller returns the coordinator's lead calls.
func (s *Server) leadCaller() (agent.LeadCaller, error) {
	if _, err := s.chief(""); err != nil {
		return nil, err
	}
	c, ok := s.app.AgentCoordinator.(agent.LeadCaller)
	if !ok {
		return nil, &api.Error{Reason: api.ReasonNotImplemented, Message: "this coordinator can't act on leads"}
	}
	return c, nil
}

// endpointError turns the coordinator's "not the chief" into the
// contract's wrong_endpoint.
func endpointError(err error) error {
	if errors.Is(err, session.ErrChiefReadOnly) {
		return errWrongEndpoint
	}
	return err
}

func (s *Server) leadList(ctx context.Context, _ *callContext, p leadListParams) ([]api.Lead, error) {
	chief, err := s.chief(p.ChiefSessionID)
	if err != nil {
		return nil, err
	}
	return s.listLeads(ctx, chief, p.IncludeClosed)
}

func (s *Server) leadMarkViewed(ctx context.Context, _ *callContext, p sessionRef) (empty, error) {
	chief, err := s.chief("")
	if err != nil {
		return empty{}, err
	}
	lead, ok, err := s.app.Sessions.GetLead(ctx, p.SessionID)
	switch {
	case err != nil:
		return empty{}, err
	case !ok:
		return empty{}, &api.Error{Reason: api.ReasonNotFound, Message: "no lead " + p.SessionID}
	case lead.ChiefSessionID != chief:
		return empty{}, errWrongEndpoint
	}
	if err := s.ws.MarkLeadViewed(ctx, p.SessionID); err != nil {
		return empty{}, err
	}
	s.changes.want(p.SessionID)
	return empty{}, nil
}

func (s *Server) leadMessage(ctx context.Context, _ *callContext, p leadMessageParams) (api.LeadMessageResult, error) {
	c, err := s.leadCaller()
	if err != nil {
		return api.LeadMessageResult{}, err
	}
	got, err := c.MessageLead(ctx, p.SessionID, p.Text, p.Interrupt)
	if err != nil {
		return api.LeadMessageResult{}, endpointError(err)
	}
	return api.LeadMessageResult{Delivered: string(got.Delivered), TurnID: got.TurnID}, nil
}

func (s *Server) leadClose(ctx context.Context, _ *callContext, p sessionRef) (leadCloseResult, error) {
	c, err := s.leadCaller()
	if err != nil {
		return leadCloseResult{}, err
	}
	callID, err := c.CloseLead(ctx, p.SessionID)
	if err != nil {
		return leadCloseResult{}, endpointError(err)
	}
	s.derived.poke(0)
	return leadCloseResult{CallID: callID}, nil
}

func (s *Server) questionAnswer(ctx context.Context, _ *callContext, p questionAnswerParams) (questionAnswerResult, error) {
	chief, err := s.chief("")
	if err != nil {
		return questionAnswerResult{}, err
	}
	q, err := s.app.Sessions.GetQuestion(ctx, p.ID)
	if err != nil {
		return questionAnswerResult{}, err
	}
	if q.ChiefSessionID != chief {
		return questionAnswerResult{}, errWrongEndpoint
	}
	sentAt, err := s.ws.AnswerLeadQuestion(ctx, p.ID, p.Text)
	if err != nil {
		return questionAnswerResult{}, endpointError(err)
	}
	return questionAnswerResult{AnswerSentAt: sentAt}, nil
}

type (
	questionListParams struct {
		ChiefSessionID string `json:"chief_session_id"`
		State          string `json:"state"`
		ChiefVerdict   string `json:"chief_verdict"`
		Since          int64  `json:"since"`
		Limit          int    `json:"limit"`
	}
	usageParams struct {
		From           int64  `json:"from"`
		To             int64  `json:"to"`
		ChiefSessionID string `json:"chief_session_id"`
	}
)

// questionList reads questions, newest first, from the shared database,
// so every endpoint answers alike; with no chief named, every chief's.
func (s *Server) questionList(ctx context.Context, _ *callContext, p questionListParams) ([]api.Question, error) {
	if p.Limit <= 0 {
		return nil, &api.Error{Reason: api.ReasonBadRequest, Message: "limit must be positive"}
	}
	qs, err := s.app.Sessions.ListQuestions(ctx, session.QuestionFilter{
		ChiefSessionID: p.ChiefSessionID, State: session.QuestionState(p.State), ChiefVerdict: session.ChiefVerdict(p.ChiefVerdict),
		Since: p.Since, Limit: p.Limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]api.Question, 0, len(qs))
	for _, q := range qs {
		out = append(out, apiconv.Question(q))
	}
	return out, nil
}

func (s *Server) usageSummary(ctx context.Context, _ *callContext, p usageParams) (api.UsageSummary, error) {
	u, err := s.app.Sessions.UsageSummary(ctx, p.From, p.To, p.ChiefSessionID)
	if errors.Is(err, session.ErrUsageRange) {
		return api.UsageSummary{}, &api.Error{Reason: api.ReasonBadRequest, Message: err.Error()}
	}
	if err != nil {
		return api.UsageSummary{}, err
	}
	return apiconv.UsageSummary(u), nil
}
