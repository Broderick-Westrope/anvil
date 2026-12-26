package apiserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

func (s *Server) listLeads(ctx context.Context, chiefID string, includeClosed bool, closedSince int64) ([]api.Lead, error) {
	rows, err := s.ws.Leads(ctx, chiefID, includeClosed, closedSince)
	if err != nil {
		return nil, err
	}
	return s.wireLeads(chiefID, rows), nil
}

// listLeadsIn is listLeads for only the leads among ids, open or closed.
func (s *Server) listLeadsIn(ctx context.Context, chiefID string, ids []string) ([]api.Lead, error) {
	rows, err := s.ws.LeadsIn(ctx, chiefID, ids)
	if err != nil {
		return nil, err
	}
	return s.wireLeads(chiefID, rows), nil
}

func (s *Server) wireLeads(chiefID string, rows []workspace.ChiefLead) []api.Lead {
	out := []api.Lead{}
	for _, row := range rows {
		l := apiconv.Lead(chiefID, row)
		s.changes.attach(&l)
		out = append(out, l)
	}
	return out
}

type (
	leadListParams struct {
		ChiefSessionID string `json:"chief_session_id"`
		IncludeClosed  bool   `json:"include_closed"`
		// ClosedSince limits the closed leads to those closed at or
		// after it, in Unix milliseconds, and alone implies
		// IncludeClosed.
		ClosedSince int64 `json:"closed_since"`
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
		AnswerSentAt int64 `json:"answer_sent_at,omitempty"`
		// TurnID is the chief's turn that carries an answer to one of
		// its own asks, which has no lead to send it to.
		TurnID string `json:"turn_id,omitempty"`
	}
	questionDismissParams struct {
		ID int64 `json:"id"`
	}
)

func (s *Server) leadMethods() map[string]method {
	return map[string]method{
		"lead.list":        {fn: handle(s.leadList), agentAllowed: true},
		"lead.artifacts":   {fn: handle(s.leadArtifacts)},
		"lead.mark_viewed": {fn: handle(s.leadMarkViewed), mutates: true},
		"lead.message":     {fn: handle(s.leadMessage), mutates: true},
		"lead.close":       {fn: handle(s.leadClose), mutates: true},
		"question.answer":  {fn: handle(s.questionAnswer), mutates: true},
		"question.dismiss": {fn: handle(s.questionDismiss), mutates: true},
		"question.list":    {fn: handle(s.questionList), agentAllowed: true},
		"usage.summary":    {fn: handle(s.usageSummary), agentAllowed: true},
	}
}

var errWrongEndpoint = &api.Error{Reason: api.ReasonWrongEndpoint, Message: "this process doesn't hold the lead's chief; send it to the endpoint whose chief_session_ids has it"}

func (s *Server) chief(chiefID string) (string, error) {
	own := s.ws.ChiefSessionID()
	if own == "" || chiefID != "" && chiefID != own {
		return "", errWrongEndpoint
	}
	return own, nil
}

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
	return s.listLeads(ctx, chief, p.IncludeClosed || p.ClosedSince > 0, p.ClosedSince)
}

// leadArtifacts reads a lead's changes on demand, closed leads included,
// which attach leaves out so a list never runs git for them. The whole
// call gets artifactsDeadline: the lead's check, its messages and reports,
// then, once a change read slot frees, git and after it gh. Whatever it
// read by then is returned, marked partial when the slot, the deadline, an
// unreadable message, task call or report, git or a failed PR lookup, a
// change's included, cut it short; only a lead it can't check is an error.
func (s *Server) leadArtifacts(ctx context.Context, _ *callContext, p sessionRef) (api.LeadArtifacts, error) {
	readCtx, cancel := context.WithTimeout(ctx, s.changes.artifactsDeadline)
	defer cancel()
	err := s.ownLead(readCtx, p.SessionID)
	if err != nil {
		return api.LeadArtifacts{}, err
	}
	work, err := s.leadWork(readCtx, p.SessionID)
	out := api.LeadArtifacts{Files: work.touchedFiles()}
	reports, reportsErr := s.app.Sessions.ListSubagentCallResults(readCtx, p.SessionID)
	err = errors.Join(err, work.unreadCalls, reportsErr)
	if err != nil {
		slog.Warn("Failed to read every message and report of a lead; its artifacts are partial", "lead", p.SessionID, "error", err)
		out.Partial = true
	}
	mentioned := reportedPRs(reports)
	out.PRs = distinctPRs(mentioned)
	if readCtx.Err() != nil {
		out.Partial = true
		return out, nil
	}
	select {
	case s.changes.reads <- struct{}{}:
		defer func() { <-s.changes.reads }()
	case <-readCtx.Done():
		out.Partial = true
		return out, nil
	}
	changes, readErr := s.changes.reader.read(readCtx, work.files, work.dirs, shell.ReflogTag(p.SessionID))
	out.Changes, out.Recorded = splitRecorded(changes, s.ws.Config().ResolvedNotesRoots())
	mined := slices.DeleteFunc(mentioned, func(pr api.PullRequest) bool {
		return slices.ContainsFunc(out.Changes, func(c api.LeadChange) bool { return c.PR != nil && strings.EqualFold(c.PR.URL, pr.URL) })
	})
	prs, prErr := s.changes.reader.pullRequests(readCtx, s.ws.WorkingDir(), mined)
	out.PRs = prs
	prUnknown := slices.ContainsFunc(changes, func(c api.LeadChange) bool { return c.PRError != "" })
	out.Partial = out.Partial || readErr != nil || prErr != nil || prUnknown || readCtx.Err() != nil
	return out, nil
}

func (s *Server) leadMarkViewed(ctx context.Context, _ *callContext, p sessionRef) (empty, error) {
	if err := s.ownLead(ctx, p.SessionID); err != nil {
		return empty{}, err
	}
	if err := s.ws.MarkLeadViewed(ctx, p.SessionID); err != nil {
		return empty{}, err
	}
	s.changes.want(p.SessionID)
	s.derived.noteLead(p.SessionID)
	return empty{}, s.derived.flush(ctx)
}

// ownLead refuses a call on a lead this process's chief doesn't hold:
// another chief's lead is wrong_endpoint, an unknown one not_found.
func (s *Server) ownLead(ctx context.Context, sessionID string) error {
	chief, err := s.chief("")
	if err != nil {
		return err
	}
	lead, ok, err := s.app.Sessions.GetLead(ctx, sessionID)
	switch {
	case err != nil:
		return err
	case !ok:
		return &api.Error{Reason: api.ReasonNotFound, Message: "no lead " + sessionID}
	case lead.ChiefSessionID != chief:
		return errWrongEndpoint
	}
	return nil
}

func (s *Server) leadMessage(ctx context.Context, _ *callContext, p leadMessageParams) (api.LeadMessageResult, error) {
	if err := s.ownLead(ctx, p.SessionID); err != nil {
		return api.LeadMessageResult{}, err
	}
	c, err := s.leadCaller()
	if err != nil {
		return api.LeadMessageResult{}, err
	}
	got, err := c.MessageLead(ctx, p.SessionID, p.Text, agent.MessageLeadOptions{Interrupt: p.Interrupt})
	if err != nil {
		return api.LeadMessageResult{}, endpointError(err)
	}
	return api.LeadMessageResult{Delivered: string(got.Delivered), TurnID: got.TurnID}, nil
}

func (s *Server) leadClose(ctx context.Context, _ *callContext, p sessionRef) (leadCloseResult, error) {
	if err := s.ownLead(ctx, p.SessionID); err != nil {
		return leadCloseResult{}, err
	}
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
	if q.IsChiefAsk() {
		if strings.TrimSpace(p.Text) == "" {
			return questionAnswerResult{}, &api.Error{Reason: api.ReasonBadRequest, Message: "an answer needs text"}
		}
		c, err := s.leadCaller()
		if err != nil {
			return questionAnswerResult{}, err
		}
		turnID, err := c.AnswerChiefAsk(ctx, p.ID, p.Text)
		if err != nil {
			return questionAnswerResult{}, endpointError(err)
		}
		s.recordQuestion(ctx, p.ID)
		return questionAnswerResult{TurnID: turnID}, nil
	}
	sentAt, err := s.ws.AnswerLeadQuestion(ctx, p.ID, p.Text)
	if err != nil {
		return questionAnswerResult{}, endpointError(err)
	}
	s.recordQuestion(ctx, p.ID)
	return questionAnswerResult{AnswerSentAt: sentAt}, nil
}

// recordQuestion runs before the call returns, so the call's cursor covers
// the change and the caller reads its own answer.
func (s *Server) recordQuestion(ctx context.Context, id int64) {
	if q, err := s.app.Sessions.GetQuestion(ctx, id); err == nil {
		s.rec.record(api.EventLeadQuestionChanged, api.ClassState, api.ScopeGlobal, "question:"+formatInt(id), apiconv.Question(q))
	}
}

func (s *Server) questionDismiss(ctx context.Context, _ *callContext, p questionDismissParams) (empty, error) {
	chief, err := s.chief("")
	if err != nil {
		return empty{}, err
	}
	q, err := s.app.Sessions.GetQuestion(ctx, p.ID)
	if err != nil {
		return empty{}, err
	}
	if q.ChiefSessionID != chief {
		return empty{}, errWrongEndpoint
	}
	c, err := s.leadCaller()
	if err != nil {
		return empty{}, err
	}
	if err := c.DismissChiefAsk(ctx, p.ID); err != nil {
		return empty{}, endpointError(err)
	}
	s.recordQuestion(ctx, p.ID)
	return empty{}, nil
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

func (s *Server) questionList(ctx context.Context, _ *callContext, p questionListParams) ([]api.Question, error) {
	state, verdict := session.QuestionState(p.State), session.ChiefVerdict(p.ChiefVerdict)
	if state != "" && !state.Valid() {
		return nil, &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("no question state %q", p.State)}
	}
	if !verdict.Valid() {
		return nil, &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("no chief verdict %q", p.ChiefVerdict)}
	}
	qs, err := s.app.Sessions.ListQuestions(ctx, session.QuestionFilter{
		ChiefSessionID: p.ChiefSessionID, State: state, ChiefVerdict: verdict,
		Since: p.Since, Limit: p.Limit,
	})
	if err != nil {
		return nil, err
	}
	out := []api.Question{}
	for _, q := range qs {
		out = append(out, apiconv.Question(q))
	}
	return out, nil
}

func (s *Server) usageSummary(ctx context.Context, _ *callContext, p usageParams) (api.UsageSummary, error) {
	u, err := s.app.Sessions.UsageSummary(ctx, p.From, p.To, p.ChiefSessionID)
	if err != nil {
		return api.UsageSummary{}, err
	}
	return apiconv.UsageSummary(u), nil
}
