package apiconv

import (
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

// Lead converts one of chiefID's leads to its wire form.
func Lead(chiefID string, l workspace.ChiefLead) api.Lead {
	wire := api.Lead{
		SessionID: l.SessionID, ChiefSessionID: chiefID, Handle: l.Handle, Title: l.Title, Label: l.Label,
		DisplayState: string(l.Display), StateSince: l.StateSince, Unseen: !l.EndSeen(),
		RunsElsewhere: l.RunsElsewhere, LastCallState: string(l.LastCallState), Cost: l.Cost,
		CreatedAt: l.CreatedAt, FinishedAt: l.FinishedAt, ViewedAt: l.ViewedAt, ClosedAt: l.ClosedAt,
	}
	if l.CurrentTool != "" {
		wire.CurrentActivity = &api.LeadActivity{Tool: l.CurrentTool}
	}
	for _, q := range l.Questions {
		wire.Questions = append(wire.Questions, Question(q))
	}
	return wire
}

// FromLead converts a wire lead back to the chief window's row.
func FromLead(l api.Lead) workspace.ChiefLead {
	row := workspace.ChiefLead{
		ChiefLead: session.ChiefLead{
			SessionID: l.SessionID, Handle: l.Handle, Title: l.Title, Label: l.Label,
			LastCallState: session.SubagentCallState(l.LastCallState), Running: l.DisplayState == string(session.LeadWorking),
			CreatedAt: l.CreatedAt, FinishedAt: l.FinishedAt, ViewedAt: l.ViewedAt, ClosedAt: l.ClosedAt, Cost: l.Cost,
		},
		Display: session.LeadState(l.DisplayState), StateSince: l.StateSince, RunsElsewhere: l.RunsElsewhere,
	}
	if l.CurrentActivity != nil {
		row.CurrentTool = l.CurrentActivity.Tool
	}
	for _, q := range l.Questions {
		row.Questions = append(row.Questions, FromQuestion(q))
	}
	return row
}

// Question converts a lead's question to its wire form.
func Question(q session.LeadQuestion) api.Question {
	wire := api.Question{
		QuestionID: q.ID, LeadID: q.LeadSessionID, ChiefID: q.ChiefSessionID, State: string(q.State),
		Body: q.Body, Proposal: q.Proposal, Answer: q.Answer, Dismissal: q.Dismissal,
		AnswerSentAt: q.AnswerSentAt, CreatedAt: q.CreatedAt, ResolvedAt: q.ResolvedAt,
		Handle: q.Handle, LeadTitle: q.LeadTitle,
	}
	if q.ChiefVerdict != session.ChiefVerdictNone {
		wire.Chief = &api.ChiefVerdict{Verdict: string(q.ChiefVerdict), Reason: q.ChiefReason}
	}
	return wire
}

// FromQuestion converts a wire question back.
func FromQuestion(q api.Question) session.LeadQuestion {
	lq := session.LeadQuestion{
		ID: q.QuestionID, LeadSessionID: q.LeadID, ChiefSessionID: q.ChiefID, State: session.QuestionState(q.State),
		Body: q.Body, Proposal: q.Proposal, Answer: q.Answer, Dismissal: q.Dismissal,
		AnswerSentAt: q.AnswerSentAt, CreatedAt: q.CreatedAt, ResolvedAt: q.ResolvedAt,
		Handle: q.Handle, LeadTitle: q.LeadTitle,
	}
	if q.Chief != nil {
		lq.ChiefVerdict = session.ChiefVerdict(q.Chief.Verdict)
		lq.ChiefReason = q.Chief.Reason
	}
	return lq
}

// UsageSummary converts a usage summary.
func UsageSummary(u session.UsageSummary) api.UsageSummary {
	out := api.UsageSummary{From: u.From, To: u.To, Chiefs: []api.ChiefUsage{}}
	for _, c := range u.Chiefs {
		chief := api.ChiefUsage{ChiefSessionID: c.ChiefSessionID, Cost: c.Cost, OwnCost: c.OwnCost, Leads: []api.LeadUsage{}}
		for _, l := range c.Leads {
			chief.Leads = append(chief.Leads, api.LeadUsage{SessionID: l.SessionID, Cost: l.Cost})
		}
		out.Chiefs = append(out.Chiefs, chief)
	}
	return out
}
