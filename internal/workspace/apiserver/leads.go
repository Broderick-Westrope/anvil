package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// leadSweep is how often the chief's leads are re-read even when nothing
// changed here, so a lead whose host process died shows interrupted.
const leadSweep = 30 * time.Second

// leads publishes the chief's leads and their questions as entities. The
// sources that change them only nudge it, and it reads the database on its
// own goroutine, never on a publisher's.
type leads struct {
	s    *Server
	wake chan struct{}

	mu        sync.Mutex
	questions map[int64]struct{}

	// last is what was last published for each unclosed lead; only run's
	// goroutine touches it.
	last map[string][]byte
}

func newLeads(s *Server) *leads {
	return &leads{s: s, wake: make(chan struct{}, 1), questions: map[int64]struct{}{}, last: map[string][]byte{}}
}

// poke asks for the leads to be published again, and question questionID
// too when it isn't 0.
func (l *leads) poke(questionID int64) {
	if questionID != 0 {
		l.mu.Lock()
		l.questions[questionID] = struct{}{}
		l.mu.Unlock()
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *leads) run(sweep time.Duration) {
	tick := time.NewTicker(sweep)
	defer tick.Stop()
	for {
		select {
		case <-l.s.ctx.Done():
			return
		case <-l.wake:
		case <-tick.C:
		}
		l.publish(l.s.ctx)
	}
}

func (l *leads) publish(ctx context.Context) {
	l.mu.Lock()
	ids := make([]int64, 0, len(l.questions))
	for id := range l.questions {
		ids = append(ids, id)
	}
	clear(l.questions)
	l.mu.Unlock()
	slices.Sort(ids)
	for _, id := range ids {
		q, err := l.s.app.Sessions.GetQuestion(ctx, id)
		if err != nil {
			slog.Warn("Failed to read a lead question for the api journal", "question", id, "error", err)
			continue
		}
		l.s.rec.record(api.EventLeadQuestionChanged, api.ClassState, api.ScopeGlobal, "question:"+formatInt(id), apiconv.Question(q))
	}

	chief := l.s.ws.ChiefSessionID()
	if chief == "" {
		return
	}
	rows, err := l.s.ws.Leads(ctx, chief, true)
	if err != nil {
		slog.Warn("Failed to read the chief's leads for the api journal", "error", err)
		return
	}
	for _, row := range rows {
		wire := apiconv.Lead(chief, row)
		raw, err := json.Marshal(wire)
		if err != nil {
			continue
		}
		prev, known := l.last[wire.SessionID]
		closed := wire.ClosedAt != 0
		if closed && !known || bytes.Equal(prev, raw) {
			continue
		}
		l.s.rec.record(api.EventLeadChanged, api.ClassState, api.ScopeGlobal, "lead:"+wire.SessionID, wire)
		if closed {
			delete(l.last, wire.SessionID)
		} else {
			l.last[wire.SessionID] = raw
		}
	}
}

// list returns chiefID's leads, as this process sees them.
func (l *leads) list(ctx context.Context, chiefID string, includeClosed bool) ([]api.Lead, error) {
	rows, err := l.s.ws.Leads(ctx, chiefID, includeClosed)
	if err != nil {
		return nil, err
	}
	out := make([]api.Lead, 0, len(rows))
	for _, row := range rows {
		out = append(out, apiconv.Lead(chiefID, row))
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
	return s.leads.list(ctx, chief, p.IncludeClosed)
}

func (s *Server) leadMarkViewed(ctx context.Context, _ *callContext, p sessionRef) (empty, error) {
	if err := s.ws.MarkLeadViewed(ctx, p.SessionID); err != nil {
		return empty{}, err
	}
	s.leads.poke(0)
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
	s.leads.poke(0)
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
