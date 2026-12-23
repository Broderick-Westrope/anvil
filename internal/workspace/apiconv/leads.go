package apiconv

import (
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func Lead(chiefID string, l workspace.ChiefLead) api.Lead {
	wire := api.Lead{
		SessionID: l.SessionID, ChiefSessionID: chiefID, Handle: l.Handle, Title: l.Title, Label: l.Label,
		DisplayState: string(l.Display), StateSince: l.StateSince, Unseen: l.Unseen(), LastActivityAt: l.LastActivityAt(),
		RunsElsewhere: l.RunsElsewhere, LastCallState: string(l.LastCallState), Cost: l.Cost,
		CreatedAt: l.CreatedAt, FinishedAt: l.FinishedAt, ViewedAt: l.ViewedAt, ClosedAt: l.ClosedAt,
		ClosedBy: string(l.ClosedBy), Result: leadResult(l.LastCallResult), WaitingOn: l.WaitingOn,
	}
	if l.CurrentTool != "" {
		wire.CurrentActivity = &api.LeadActivity{Tool: l.CurrentTool, Description: l.CurrentToolDescription}
	}
	for _, q := range l.Questions {
		wire.Questions = append(wire.Questions, Question(q))
	}
	if a := l.Asked; a != nil {
		wire.Asked = &api.LeadAsked{
			Kind: string(a.Kind), Text: a.Text, Question: a.Question, At: a.At, ChiefMessageID: a.ChiefMessageID, Via: a.Via,
		}
	}
	return wire
}

// leadResult is a lead call's report from its stored notice, without the
// subagent_id line the parent needs to resume it, and with any block about
// its background jobs, which is for the chief's model, as a tidy line.
func leadResult(notice string) string {
	body := jobevents.TidyJobsBlocks(jobevents.SubagentResultBody(notice))
	if i := strings.LastIndex(body, "\n\nsubagent_id: "); i >= 0 && !strings.Contains(body[i+2:], "\n") {
		body = body[:i]
	}
	return body
}

func FromLead(l api.Lead) workspace.ChiefLead {
	row := workspace.ChiefLead{
		ChiefLead: session.ChiefLead{
			SessionID: l.SessionID, Handle: l.Handle, Title: l.Title, Label: l.Label,
			LastCallState: session.SubagentCallState(l.LastCallState), Running: l.DisplayState == string(session.LeadWorking),
			CreatedAt: l.CreatedAt, FinishedAt: l.FinishedAt, ViewedAt: l.ViewedAt, ClosedAt: l.ClosedAt, Cost: l.Cost,
			ClosedBy: session.LeadCloser(l.ClosedBy), WaitingOn: l.WaitingOn,
		},
		Display: session.LeadState(l.DisplayState), StateSince: l.StateSince, RunsElsewhere: l.RunsElsewhere,
	}
	// The wire has no question time, so the latest activity stands in for
	// it: activity later than the work's end can only be a question, and a
	// stand-in no later than it moves neither Unseen nor LastActivityAt.
	// Nor has it a closed lead's work end, which is not FinishedAt (its
	// close call's end), so when the lead is unseen the activity stands in
	// for that too, which keeps it unseen through the end's second.
	row.LastQuestionAt = l.LastActivityAt
	if l.Unseen {
		row.PrevCallState, row.PrevCallFinishedAt = session.SubagentCallCompleted, l.LastActivityAt
	}
	if l.CurrentActivity != nil {
		row.CurrentTool = l.CurrentActivity.Tool
		row.CurrentToolDescription = l.CurrentActivity.Description
	}
	for _, q := range l.Questions {
		row.Questions = append(row.Questions, FromQuestion(q))
	}
	if a := l.Asked; a != nil {
		row.Asked = &session.LeadAsked{
			Kind: session.LeadAskedKind(a.Kind), Text: a.Text, Question: a.Question, At: a.At, ChiefMessageID: a.ChiefMessageID, Via: a.Via,
		}
	}
	return row
}

func Question(q session.LeadQuestion) api.Question {
	wire := api.Question{
		QuestionID: q.ID, LeadID: q.LeadSessionID, ChiefID: q.ChiefSessionID, State: string(q.State),
		Body: q.Body, Proposal: q.Proposal, Answer: q.Answer, Dismissal: q.Dismissal,
		AnswerSentAt: q.AnswerSentAt, CreatedAt: q.CreatedAt, ResolvedAt: q.ResolvedAt,
		Handle: q.Handle, LeadTitle: q.LeadTitle, UpdatedAt: q.UpdatedAt,
		NotifiedAt: q.NotifiedAt, WakeHeldAt: q.WakeHeldAt, WakeHeldReason: string(q.WakeHeldReason),
	}
	if q.ChiefVerdict != session.ChiefVerdictNone {
		wire.Chief = &api.ChiefVerdict{Verdict: string(q.ChiefVerdict), Reason: q.ChiefReason}
	}
	return wire
}

func FromQuestion(q api.Question) session.LeadQuestion {
	lq := session.LeadQuestion{
		ID: q.QuestionID, LeadSessionID: q.LeadID, ChiefSessionID: q.ChiefID, State: session.QuestionState(q.State),
		Body: q.Body, Proposal: q.Proposal, Answer: q.Answer, Dismissal: q.Dismissal,
		AnswerSentAt: q.AnswerSentAt, CreatedAt: q.CreatedAt, ResolvedAt: q.ResolvedAt,
		Handle: q.Handle, LeadTitle: q.LeadTitle, UpdatedAt: q.UpdatedAt,
		NotifiedAt: q.NotifiedAt, WakeHeldAt: q.WakeHeldAt, WakeHeldReason: session.WakeHeldReason(q.WakeHeldReason),
	}
	if q.Chief != nil {
		lq.ChiefVerdict = session.ChiefVerdict(q.Chief.Verdict)
		lq.ChiefReason = q.Chief.Reason
	}
	return lq
}

func UsageSummary(u session.UsageSummary) api.UsageSummary {
	out := api.UsageSummary{From: u.From, To: u.To, Chiefs: []api.ChiefUsage{}}
	for _, c := range u.Chiefs {
		chief := api.ChiefUsage{ChiefSessionID: c.ChiefSessionID, Cost: c.Cost, OwnCost: c.OwnCost, Leads: []api.LeadUsage{}}
		for _, l := range c.Leads {
			chief.Leads = append(chief.Leads, api.LeadUsage{SessionID: l.SessionID, Cost: l.Cost, Handle: l.Handle, Label: l.Label})
		}
		out.Chiefs = append(out.Chiefs, chief)
	}
	return out
}
