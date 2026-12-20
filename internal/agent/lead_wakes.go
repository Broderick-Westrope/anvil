package agent

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// The chief's wake budgets only stop runaway loops: a chief and its leads
// feeding each other notices with nobody watching. Legitimate unattended
// work stays well inside them, so the user can be away for hours and come
// back to work that continued or says what it needs. All three reset on
// user input.
const (
	// maxLeadWakes bounds how often one lead's finished results wake an
	// idle chief. A lead's task ends when it reports done, and the chief
	// resumes it only to correct or finish what it reported, so a lead
	// past this is bouncing off the chief rather than making progress.
	maxLeadWakes = 20
	// maxChiefWakes bounds the chief's wakes for results in total, so a
	// chief that starts leads from its own wakes stops after about that
	// many turns. Question wakes don't count.
	maxChiefWakes = 60
	// maxLeadQuestionWakes bounds how often one lead's questions wake an
	// idle chief. A question means the lead is blocked, so questions get
	// past the result budgets above; this only stops a lead re-asking in a
	// loop.
	maxLeadQuestionWakes = 30
)

// leadWakeCount is how often one lead's notices woke the chief since its
// last user input.
type leadWakeCount struct {
	results, questions int
}

// leadWakesLeft reports whether a pending waking notice of sessionID that
// deliverable allows is a question from a lead with question wakes left,
// and whether one is a result from a lead with result wakes left. The
// caller holds the dispatch lock.
func (a *sessionAgent) leadWakesLeft(sessionID string, deliverable jobevents.Deliverable) (question, result bool) {
	if a.jobEvents == nil {
		return false, false
	}
	counts, _ := a.leadWakes.Get(sessionID)
	for _, r := range a.jobEvents.WakingResults(sessionID, deliverable) {
		count := counts[r.Source]
		if r.Kind == jobevents.ResultQuestion {
			question = question || count.questions < maxLeadQuestionWakes
		} else {
			result = result || count.results < maxLeadWakes
		}
	}
	return question, result
}

// chargeLeadWakes charges a wake's first delivery to each lead whose
// waking notices it delivered: once for its questions and once for its
// results.
func (a *sessionAgent) chargeLeadWakes(sessionID string, woke []jobevents.ChildResult) {
	if !a.leadWakeBudget || len(woke) == 0 {
		return
	}
	unlock := a.lockDispatch(sessionID)
	defer unlock()
	old, _ := a.leadWakes.Get(sessionID)
	counts := maps.Clone(old)
	if counts == nil {
		counts = make(map[string]leadWakeCount, len(woke))
	}
	charged := make(map[string]leadWakeCount, len(woke))
	for _, r := range woke {
		c := charged[r.Source]
		if r.Kind == jobevents.ResultQuestion {
			c.questions = 1
		} else {
			c.results = 1
		}
		charged[r.Source] = c
	}
	for lead, c := range charged {
		count := counts[lead]
		count.questions += c.questions
		count.results += c.results
		counts[lead] = count
	}
	a.leadWakes.Set(sessionID, counts)
}

// logWake records at INFO what a wake that delivered notices brought, so
// the log shows every wake beside the refusals.
func logWake(sessionID string, woke []jobevents.ChildResult) {
	var questions, results int
	var leads []string
	for _, r := range woke {
		if r.Kind == jobevents.ResultQuestion {
			questions++
		} else {
			results++
		}
		if !slices.Contains(leads, r.Source) {
			leads = append(leads, r.Source)
		}
	}
	slog.Info("Woke with notices", "session_id", sessionID, "questions", questions, "results", results, "from", leads)
}

// holdQuestionWakes records on each question pending for the chief in
// sessionID that a wake was refused for reason.
func (a *sessionAgent) holdQuestionWakes(ctx context.Context, sessionID string, reason session.WakeHeldReason) {
	if a.leadWakeBudget {
		holdQuestionWakes(ctx, questionHolds{a.sessions, a.jobEvents, a.notify, a.onQuestionsChanged}, sessionID, reason)
	}
}

// questionHolds is what recording a held wake needs: where questions are
// stored and queued, where to tell the user, and who hears changed
// questions. notify and onChanged may be nil.
type questionHolds struct {
	sessions  session.Service
	events    *jobevents.Store
	notify    pubsub.Publisher[notify.Notification]
	onChanged func(context.Context, []int64)
}

// holdQuestionWakes records on each question pending in h.events for
// sessionID that a wake was held for reason, as recordHeldQuestions does.
func holdQuestionWakes(ctx context.Context, h questionHolds, sessionID string, reason session.WakeHeldReason) {
	if h.events == nil {
		return
	}
	var ids []int64
	// Questions have no start, so every branch may receive them.
	for _, r := range h.events.WakingResults(sessionID, nil) {
		if r.Kind == jobevents.ResultQuestion {
			ids = append(ids, r.QuestionID)
		}
	}
	recordHeldQuestions(ctx, h, sessionID, ids, reason)
}

// recordHeldQuestions records that the questions ids, pending for the
// chief in sessionID, had a wake held for reason. For questions newly
// held, or held for a new reason, it tells h.onChanged and notifies the
// user, since nothing else tells him while he's away.
func recordHeldQuestions(ctx context.Context, h questionHolds, sessionID string, ids []int64, reason session.WakeHeldReason) {
	if len(ids) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	changed, err := h.sessions.HoldQuestionWakes(ctx, ids, time.Now(), reason)
	if err != nil {
		slog.Warn("Failed to record a held wake on lead questions", "session_id", sessionID, "reason", reason, "error", err)
	}
	if len(changed) == 0 {
		return
	}
	slog.Info("Held the chief's wake with lead questions waiting", "session_id", sessionID, "reason", reason, "questions", changed)
	if h.onChanged != nil {
		h.onChanged(ctx, changed)
	}
	var title string
	if sess, err := h.sessions.Get(ctx, sessionID); err == nil {
		title = sess.Title
	}
	publishSure(ctx, h.notify, notify.Notification{
		SessionID: sessionID, SessionTitle: title, Type: notify.TypeWakeHeld, Detail: string(reason),
	})
}

// HoldWake implements Coordinator for a wake a client's draft held. Only
// the chief's process records held wakes; questions belong to the chief
// session, so other sessions have none to record.
func (c *coordinator) HoldWake(ctx context.Context, sessionID string) {
	if c.chiefMode() {
		holdQuestionWakes(ctx, c.questionHolds(), sessionID, session.WakeHeldDraft)
	}
}

func (c *coordinator) questionHolds() questionHolds {
	return questionHolds{c.sessions, c.jobEvents, c.notify, c.publishQuestions}
}
