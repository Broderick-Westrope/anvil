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
// back to work that continued or says what it needs. The chief's reset on
// user input, a lead's job wakes on any resume of it by the chief or user.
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
	// idle chief, and maxChiefQuestionWakes all leads' questions. A
	// question means its lead is blocked, so questions get past the result
	// budgets above; these only stop a lead re-asking in a loop, or a chief
	// that starts a new lead from each question's wake.
	maxLeadQuestionWakes  = 30
	maxChiefQuestionWakes = 100
	// maxLeadJobWakes bounds how often in a row a lead's own jobs wake it.
	// A watcher wakes its lead once when it ends; a lead past this keeps
	// starting jobs from its wakes, so its chief takes over.
	maxLeadJobWakes = 5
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
	asked := 0
	for _, count := range counts {
		asked += count.questions
	}
	for _, r := range a.jobEvents.WakingResults(sessionID, deliverable) {
		count := counts[r.Source]
		if r.Kind == jobevents.ResultQuestion {
			question = question || (count.questions < maxLeadQuestionWakes && asked < maxChiefQuestionWakes)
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

// logWake records at INFO the waking notices a wake delivered, so the log
// shows every wake beside the refusals.
func logWake(sessionID string, woke []jobevents.ChildResult) {
	var from []string
	for _, r := range woke {
		if !slices.Contains(from, r.Source) {
			from = append(from, r.Source)
		}
	}
	slog.Info("Woke with notices", "session_id", sessionID, "waking", len(woke), "from", from)
}

// holdQuestionWakes records on each question pending for the chief in
// sessionID that a wake was refused for reason.
func (a *sessionAgent) holdQuestionWakes(ctx context.Context, sessionID string, reason session.WakeHeldReason) {
	if a.leadWakeBudget {
		holdQuestionWakes(ctx, questionHolds{sessions: a.sessions, events: a.jobEvents, notify: a.notify, onChanged: a.onQuestionsChanged}, sessionID, reason)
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
// chief in sessionID, had a wake held for reason, and tells h.onChanged of
// the questions newly held or held for a new reason. A hold that lasts
// until the user acts notifies him, since nothing else tells him while
// he's away, but only once while held questions wait: a draft hold ends
// on its own, and a lead asking in a loop shouldn't notify per question.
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
	if reason == session.WakeHeldDraft || alreadyHeld(ctx, h.sessions, sessionID, changed) {
		return
	}
	var title string
	if sess, err := h.sessions.Get(ctx, sessionID); err == nil {
		title = sess.Title
	}
	publishSure(ctx, h.notify, notify.Notification{
		SessionID: sessionID, SessionTitle: title, Type: notify.TypeWakeHeld, Detail: string(reason),
	})
}

// alreadyHeld reports whether a question of chiefID other than changed
// still waits undelivered after a lasting hold, so the user was already
// told. An error counts as told, to err on the quiet side.
func alreadyHeld(ctx context.Context, sessions session.Service, chiefID string, changed []int64) bool {
	waiting, err := sessions.ListUndeliveredQuestions(ctx, chiefID)
	if err != nil {
		slog.Warn("Failed to list held lead questions", "session_id", chiefID, "error", err)
		return true
	}
	for _, q := range waiting {
		if !slices.Contains(changed, q.ID) && q.WakeHeldReason != session.WakeHeldNone && q.WakeHeldReason != session.WakeHeldDraft {
			return true
		}
	}
	return false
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
	return questionHolds{sessions: c.sessions, events: c.jobEvents, notify: c.notify, onChanged: c.publishQuestions}
}
