package model

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestViewLeadDerivesItsDisplayState(t *testing.T) {
	t.Parallel()
	delivered := session.LeadQuestion{ID: 1, State: session.QuestionOpen, NotifiedAt: 10}
	held := session.LeadQuestion{ID: 2, State: session.QuestionOpen, WakeHeldAt: 10}
	undelivered := session.LeadQuestion{ID: 3, State: session.QuestionOpen}
	inFlight := session.LeadQuestion{ID: 4, State: session.QuestionOpen, NotifiedAt: 10, AnswerSentAt: 20}
	proposed := session.LeadQuestion{ID: 5, State: session.QuestionProposed, Proposal: "no"}
	proposedInFlight := session.LeadQuestion{ID: 7, State: session.QuestionProposed, Proposal: "no", AnswerSentAt: 20}
	dismissing := session.LeadQuestion{ID: 6, State: session.QuestionOpen, NotifiedAt: 10, AnswerSentAt: 20, Dismissal: true}
	ended := func(state session.SubagentCallState, finished, viewed int64) session.ChiefLead {
		return session.ChiefLead{LastCallState: state, FinishedAt: finished, ViewedAt: viewed}
	}
	running := session.ChiefLead{LastCallState: session.SubagentCallRunning, Running: true}
	waiting := func(lead session.ChiefLead) session.ChiefLead {
		lead.WaitingOn = "job: gh pr checks --watch"
		return lead
	}
	withQuestions := func(lead session.ChiefLead, qs ...session.LeadQuestion) session.ChiefLead {
		lead.Questions = qs
		return lead
	}

	tests := map[string]struct {
		lead      session.ChiefLead
		chiefBusy bool
		onScreen  bool
		want      leadState
		asking    int
		withChief int
	}{
		"proposed question":                     {lead: withQuestions(running, proposed), chiefBusy: true, want: leadNeedsYou, asking: 1},
		"open question delivered, chief idle":   {lead: withQuestions(running, delivered), want: leadNeedsYou, asking: 1},
		"open question with its wake held":      {lead: withQuestions(running, held), want: leadNeedsYou, asking: 1},
		"open question, chief working":          {lead: withQuestions(running, delivered), chiefBusy: true, want: leadWorking, withChief: 1},
		"open question not yet delivered":       {lead: withQuestions(running, undelivered), want: leadWorking, withChief: 1},
		"answer in flight":                      {lead: withQuestions(running, inFlight), want: leadWorking, withChief: 1},
		"proposed, answer in flight":            {lead: withQuestions(running, proposedInFlight), chiefBusy: true, want: leadWorking},
		"dismissal in flight":                   {lead: withQuestions(running, dismissing), want: leadWorking},
		"a question after a dismissal":          {lead: withQuestions(running, dismissing, delivered), want: leadNeedsYou, asking: 1},
		"failed, unseen":                        {lead: ended(session.SubagentCallFailed, 100_000, 50_000), want: leadError},
		"failed, seen since":                    {lead: ended(session.SubagentCallFailed, 100_000, 101_000), want: leadIdle},
		"failed, viewed in the second it ended": {lead: ended(session.SubagentCallFailed, 100_000, 100_500), want: leadError},
		"failed on screen":                      {lead: ended(session.SubagentCallFailed, 100_000, 50_000), onScreen: true, want: leadIdle},
		"running":                               {lead: running, want: leadWorking},
		"completed, unseen":                     {lead: ended(session.SubagentCallCompleted, 100_000, 50_000), want: leadDone},
		"completed, seen since":                 {lead: ended(session.SubagentCallCompleted, 100_000, 120_000), want: leadIdle},
		"completed on screen":                   {lead: ended(session.SubagentCallCompleted, 100_000, 0), onScreen: true, want: leadIdle},
		"interrupted":                           {lead: ended(session.SubagentCallInterrupted, 100_000, 200_000), want: leadInterrupted},
		"cancelled":                             {lead: ended(session.SubagentCallCancelled, 100_000, 0), want: leadIdle},
		"never ran":                             {lead: session.ChiefLead{}, want: leadIdle},
		"failed with a question":                {lead: withQuestions(ended(session.SubagentCallFailed, 100_000, 0), delivered), want: leadNeedsYou, asking: 1},
		"waiting on its job, unseen":            {lead: waiting(ended(session.SubagentCallCompleted, 100_000, 50_000)), want: leadWaiting},
		"waiting on its job, seen since":        {lead: waiting(ended(session.SubagentCallCompleted, 100_000, 120_000)), want: leadWaiting},
		"waiting with a question":               {lead: withQuestions(waiting(ended(session.SubagentCallCompleted, 100_000, 0)), delivered), want: leadNeedsYou, asking: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := viewLead(leadRows(tc.lead)[0], tc.chiefBusy, tc.onScreen)

			require.Equal(t, tc.want, got.state, "state %s", got.state)
			require.Len(t, got.asking, tc.asking)
			require.Len(t, got.withChief, tc.withChief)
		})
	}
}
