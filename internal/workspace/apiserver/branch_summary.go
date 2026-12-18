package apiserver

import (
	"context"

	"github.com/Broderick-Westrope/anvil/internal/agent"
)

type (
	branchSummaryStartParams struct {
		SessionID  string `json:"session_id"`
		FromLeafID string `json:"from_leaf_id"`
		TargetID   string `json:"target_id"`
		Agent      string `json:"agent"`
		Focus      string `json:"focus"`
		// ChildSessionID is the session the summarizer runs in, which the
		// client picks so it can show the run; generated when empty.
		ChildSessionID string `json:"child_session_id"`
	}
	runResult struct {
		RunID string `json:"run_id"`
	}
	summaryRef struct {
		SessionID string `json:"session_id"`
		SummaryID string `json:"summary_id"`
	}
	branchWorthParams struct {
		FromLeafID string `json:"from_leaf_id"`
		TargetID   string `json:"target_id"`
	}
	worthResult struct {
		Worth bool `json:"worth"`
	}
)

func (s *Server) branchSummaryMethods() map[string]method {
	return map[string]method{
		"branch_summary.start":   {fn: handle(s.branchSummaryStart), mutates: true},
		"branch_summary.cancel":  {fn: handle(s.branchSummaryCancel), mutates: true},
		"branch_summary.discard": {fn: handle(s.branchSummaryDiscard), mutates: true},
		"branch_summary.agents":  {fn: handle(s.branchSummaryAgents), agentAllowed: true},
		"branch_summary.worth":   {fn: handle(s.branchSummaryWorth), agentAllowed: true},
	}
}

func (s *Server) branchSummaryStart(_ context.Context, _ *callContext, p branchSummaryStartParams) (runResult, error) {
	id, err := s.ws.AgentStartBranchSummary(agent.BranchSummaryRequest{
		SessionID: p.SessionID, FromLeafID: p.FromLeafID, TargetID: p.TargetID,
		Agent: p.Agent, Focus: p.Focus, ChildSessionID: p.ChildSessionID,
	})
	if err != nil {
		return runResult{}, err
	}
	return runResult{RunID: id}, nil
}

func (s *Server) branchSummaryCancel(_ context.Context, _ *callContext, p sessionRef) (empty, error) {
	s.ws.AgentCancelBranchSummary(p.SessionID)
	return empty{}, nil
}

func (s *Server) branchSummaryDiscard(ctx context.Context, _ *callContext, p summaryRef) (empty, error) {
	return empty{}, s.ws.AgentDiscardBranchSummary(ctx, p.SessionID, p.SummaryID)
}

func (s *Server) branchSummaryAgents(context.Context, *callContext, empty) ([]string, error) {
	agents := s.ws.AgentBranchSummarizers()
	if agents == nil {
		agents = []string{}
	}
	return agents, nil
}

func (s *Server) branchSummaryWorth(ctx context.Context, _ *callContext, p branchWorthParams) (worthResult, error) {
	worth, err := s.ws.AgentBranchWorthSummarizing(ctx, p.FromLeafID, p.TargetID)
	if err != nil {
		return worthResult{}, err
	}
	return worthResult{Worth: worth}, nil
}
