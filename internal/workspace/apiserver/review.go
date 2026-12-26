package apiserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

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
	owner, ok, err := s.reviewOwner(ctx, chief, p.Worktree, p.Branch)
	if err != nil {
		// Ownership unknown isn't "no owner": falling back could hand
		// the review to the wrong chief.
		return api.ReviewResult{}, err
	}
	if ok {
		c, err := s.leadCaller()
		if err != nil {
			return api.ReviewResult{}, err
		}
		got, err := c.MessageLead(ctx, owner, text, agent.MessageLeadOptions{Untyped: true})
		if err != nil {
			return api.ReviewResult{}, endpointError(err)
		}
		return api.ReviewResult{Delivered: string(got.Delivered), SessionID: owner, TurnID: got.TurnID}, nil
	}
	if p.OwnerOnly {
		return api.ReviewResult{}, notOwner
	}
	ticket, err := s.turns.submit(ctx, chief, text, agent.QueuedInput{Text: text, Untyped: true})
	if err != nil {
		return api.ReviewResult{}, err
	}
	return api.ReviewResult{Delivered: string(agent.LeadMessageToChief), SessionID: chief, TurnID: ticket.TurnID}, nil
}

func (s *Server) reviewOwner(ctx context.Context, chief, worktree, branch string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, reviewRouteBudget)
	defer cancel()
	current, onDefault, err := s.changes.reader.routeKey(ctx, worktree)
	if err != nil {
		return "", false, fmt.Errorf("find the review's owner: %w", err)
	}
	if current != branch || onDefault {
		return "", false, nil
	}
	reviewed, err := s.changes.reader.toplevel(ctx, worktree)
	if err != nil {
		return "", false, fmt.Errorf("find the review's owner: %w", err)
	}
	leads, err := s.listLeads(ctx, chief, false, 0)
	if err != nil {
		return "", false, err
	}
	var owner api.Lead
	logs := repoLogs{}
	for _, l := range leads {
		work, err := s.leadWork(ctx, l.SessionID)
		if err = errors.Join(err, work.unreadCalls); err != nil {
			return "", false, fmt.Errorf("find the review's owner: %w", err)
		}
		byWorktree, err := s.changes.reader.worktrees(ctx, work.files)
		if err != nil {
			return "", false, fmt.Errorf("find the review's owner: %w", err)
		}
		_, wrote := byWorktree[reviewed]
		commits, err := s.changes.reader.commitsIn(ctx, reviewed, shell.ReflogTag(l.SessionID), logs)
		if err != nil {
			return "", false, fmt.Errorf("find the review's owner: %w", err)
		}
		committed := slices.ContainsFunc(commits.list, func(c api.LeadCommit) bool {
			_, err := s.changes.reader.git(ctx, reviewed, "merge-base", "--is-ancestor", c.SHA, "HEAD")
			return err == nil
		})
		if (wrote || committed) && l.StateSince >= owner.StateSince {
			owner = l
		}
	}
	if err := ctx.Err(); err != nil {
		return "", false, fmt.Errorf("find the review's owner: %w", err)
	}
	return owner.SessionID, owner.SessionID != "", nil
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
