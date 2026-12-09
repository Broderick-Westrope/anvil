package agent

import (
	"context"
	"log/slog"
	"maps"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

const (
	// maxLeadWakes bounds how often one lead's questions and finished
	// results wake an idle chief without user input, so one chatty lead
	// can't use up the others' budget.
	maxLeadWakes = 3
	// maxChiefWakes bounds the chief's wakes per user input in total, so a
	// chief that starts leads from its wakes can't run unattended for long.
	maxChiefWakes = 12
)

// leadWakeLeft reports whether a pending waking notice of sessionID that
// deliverable allows comes from a lead with wakes left. The caller holds
// the dispatch lock.
func (a *sessionAgent) leadWakeLeft(sessionID string, deliverable jobevents.Deliverable) bool {
	if a.jobEvents == nil {
		return false
	}
	counts, _ := a.leadWakes.Get(sessionID)
	for _, r := range a.jobEvents.WakingResults(sessionID, deliverable) {
		if counts[r.Source] < maxLeadWakes {
			return true
		}
	}
	return false
}

// chargeLeadWakes charges a wake's first delivery to each lead whose
// waking notice it delivered.
func (a *sessionAgent) chargeLeadWakes(sessionID string, leads []string) {
	if !a.leadWakeBudget || len(leads) == 0 {
		return
	}
	unlock := a.lockDispatch(sessionID)
	defer unlock()
	old, _ := a.leadWakes.Get(sessionID)
	counts := maps.Clone(old)
	if counts == nil {
		counts = make(map[string]int, len(leads))
	}
	for _, lead := range leads {
		counts[lead]++
	}
	a.leadWakes.Set(sessionID, counts)
}

// holdQuestionWakes records on each question pending for the chief in
// sessionID that a wake was refused.
func (a *sessionAgent) holdQuestionWakes(ctx context.Context, sessionID string) {
	if a.leadWakeBudget {
		holdQuestionWakes(ctx, a.sessions, a.jobEvents, sessionID, a.onQuestionsChanged)
	}
}

// holdQuestionWakes records on each question pending in events for
// sessionID that a wake was held, and tells onChanged, if set.
func holdQuestionWakes(ctx context.Context, sessions session.Service, events *jobevents.Store, sessionID string, onChanged func(context.Context, []int64)) {
	if events == nil {
		return
	}
	var ids []int64
	// Questions have no start, so every branch may receive them.
	for _, r := range events.WakingResults(sessionID, nil) {
		if r.Kind == jobevents.ResultQuestion {
			ids = append(ids, r.QuestionID)
		}
	}
	if len(ids) == 0 {
		return
	}
	if err := sessions.HoldQuestionWakes(context.WithoutCancel(ctx), ids, time.Now()); err != nil {
		slog.Warn("Failed to record a held wake on lead questions", "session", sessionID, "error", err)
		return
	}
	if onChanged != nil {
		onChanged(ctx, ids)
	}
}

// HoldWake implements Coordinator. Only the chief's process records held
// wakes; questions belong to the chief session, so other sessions have none
// to record.
func (c *coordinator) HoldWake(ctx context.Context, sessionID string) {
	if c.chiefMode() {
		holdQuestionWakes(ctx, c.sessions, c.jobEvents, sessionID, c.publishQuestions)
	}
}
