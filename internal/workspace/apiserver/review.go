package apiserver

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
)

// reviewRouteBudget bounds how long finding a review's owner may read
// leads' changes.
const reviewRouteBudget = 15 * time.Second

type (
	reviewComment struct {
		Path    string `json:"path"`
		Line    int    `json:"line"`
		EndLine int    `json:"end_line"`
		Body    string `json:"body"`
	}
	reviewParams struct {
		Worktree  string          `json:"worktree"`
		Branch    string          `json:"branch"`
		Comments  []reviewComment `json:"comments"`
		OwnerOnly bool            `json:"owner_only"`
	}
)

func (s *Server) reviewMethods() map[string]method {
	return map[string]method{
		"review.submit": {fn: handle(s.reviewSubmit), mutates: true, editorAllowed: true},
	}
}

// reviewSubmit delivers review comments on a worktree's branch to the lead
// that changed it, as a message from the user would reach it, or with no
// such lead and owner_only unset, to this process's chief.
func (s *Server) reviewSubmit(ctx context.Context, _ *callContext, p reviewParams) (api.ReviewResult, error) {
	if len(p.Comments) == 0 || p.Worktree == "" || p.Branch == "" {
		return api.ReviewResult{}, &api.Error{Reason: api.ReasonBadRequest, Message: "a review needs a worktree, a branch and comments"}
	}
	chief := s.ws.ChiefSessionID()
	notOwner := &api.Error{Reason: api.ReasonNotOwner, Message: fmt.Sprintf("no lead here changed %s on %s", p.Branch, p.Worktree)}
	if chief == "" {
		return api.ReviewResult{}, notOwner
	}
	text := formatReview(p)
	if owner, ok := s.reviewOwner(ctx, chief, p.Worktree, p.Branch); ok {
		c, err := s.leadCaller()
		if err != nil {
			return api.ReviewResult{}, err
		}
		got, err := c.MessageLead(ctx, owner, text, false)
		if err != nil {
			return api.ReviewResult{}, endpointError(err)
		}
		return api.ReviewResult{Delivered: string(got.Delivered), SessionID: owner, TurnID: got.TurnID}, nil
	}
	if p.OwnerOnly {
		return api.ReviewResult{}, notOwner
	}
	ticket, err := s.turns.submit(ctx, chief, text, agent.QueuedInput{Text: text})
	if err != nil {
		return api.ReviewResult{}, err
	}
	return api.ReviewResult{Delivered: string(agent.LeadMessageToChief), SessionID: chief, TurnID: ticket.TurnID}, nil
}

// reviewOwner is the chief's lead with a change on branch in worktree,
// off the default branch; of several, the one that moved last.
func (s *Server) reviewOwner(ctx context.Context, chief, worktree, branch string) (string, bool) {
	if resolved, err := filepath.EvalSymlinks(worktree); err == nil {
		worktree = resolved
	}
	ctx, cancel := context.WithTimeout(ctx, reviewRouteBudget)
	defer cancel()
	leads, err := s.listLeads(ctx, chief, false)
	if err != nil {
		return "", false
	}
	var owner api.Lead
	for _, l := range leads {
		for _, c := range s.changes.routeKeys(ctx, l) {
			if c.Worktree == worktree && c.Branch == branch && !c.OnDefaultBranch && l.StateSince >= owner.StateSince {
				owner = l
			}
		}
	}
	return owner.SessionID, owner.SessionID != ""
}

func formatReview(p reviewParams) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Review comments sent from the editor on %s in %s:\n", p.Branch, p.Worktree)
	for _, c := range p.Comments {
		where := c.Path
		switch {
		case c.EndLine > c.Line:
			where = fmt.Sprintf("%s:%d-%d", c.Path, c.Line, c.EndLine)
		case c.Line > 0:
			where = fmt.Sprintf("%s:%d", c.Path, c.Line)
		}
		fmt.Fprintf(&b, "\n- %s: %s", where, strings.TrimSpace(c.Body))
	}
	return b.String()
}
