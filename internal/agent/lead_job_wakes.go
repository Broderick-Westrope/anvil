package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"charm.land/fantasy"
	"github.com/google/uuid"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// JobWakeMessagePrefix starts the message ID of a lead's job wake, so the
// ID of the call it resumes says a job woke the lead.
const JobWakeMessagePrefix = "job-wake-"

const leadJobWakePrompt = "A background job you left running ended or matched a watch you set; its notice follows. Carry on from it, and end your turn with your report as usual."

// leadJobWakes counts each lead's job wakes since a resume that wasn't
// one, holds the leads whose wake is starting, and the leads whose chief
// was told a wake was left to it, which stay unwoken until that resume.
// The zero value is ready to use.
type leadJobWakes struct {
	mu       sync.Mutex
	n        map[string]int
	starting map[string]struct{}
	told     map[string]struct{}
}

type jobWakeDecision int

const (
	jobWakeGo jobWakeDecision = iota
	// jobWakeSkip does nothing: a wake is starting, or the chief was told.
	jobWakeSkip
	jobWakeSpent
)

func (w *leadJobWakes) take(lead string) jobWakeDecision {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.n == nil {
		w.n = make(map[string]int)
		w.starting = make(map[string]struct{})
		w.told = make(map[string]struct{})
	}
	_, starting := w.starting[lead]
	_, told := w.told[lead]
	switch {
	case starting, told:
		return jobWakeSkip
	case w.n[lead] >= maxLeadJobWakes:
		w.told[lead] = struct{}{}
		return jobWakeSpent
	}
	w.n[lead]++
	w.starting[lead] = struct{}{}
	return jobWakeGo
}

// started ends lead's starting wake. A wake refused because the lead
// runs, which reads the notice itself, or because of a restart, whose next
// host wakes it, is given back; a wake that failed otherwise leaves the
// lead to its chief, which is told.
func (w *leadJobWakes) started(lead string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.starting, lead)
	switch {
	case err == nil:
	case retriedLater(err):
		w.n[lead] = max(w.n[lead]-1, 0)
	default:
		w.told[lead] = struct{}{}
	}
}

func (w *leadJobWakes) reset(lead string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.n, lead)
	delete(w.told, lead)
}

// WakeLead resumes the lead in sessionID, within its job wake budget, for
// a notice from one of its own jobs, so the lead rather than its chief
// hears from them. During a restart's drain it leaves the wake to the
// next host, which loads the job events. It reports whether sessionID is
// a lead of this process's chief, whose job notices only this rule takes,
// whether or not it woke it.
func (c *coordinator) WakeLead(ctx context.Context, sessionID string) bool {
	if c.jobEvents == nil {
		return false
	}
	if !c.chiefMode() {
		return false
	}
	leads, err := c.sessions.ChiefLeadsIn(ctx, c.chiefID(), []string{sessionID})
	if err != nil {
		slog.Warn("Failed to read a session with job notices as a lead", "session", sessionID, "error", err)
		return false
	}
	if len(leads) == 0 {
		return false
	}
	lead := leads[0]
	if lead.ClosedAt != 0 || lead.LastCallState != session.SubagentCallCompleted || c.SubagentRunning(sessionID) || c.admission.draining.Load() {
		return true
	}
	deliverable, err := c.DeliverableNotices(ctx, sessionID)
	if err != nil {
		slog.Warn("Failed to find which job notices a lead's branch may receive", "lead", lead.Handle, "error", err)
		return true
	}
	if !c.jobEvents.HasPending(sessionID, deliverable) {
		return true
	}
	switch c.leadJobWakes.take(sessionID) {
	case jobWakeSkip:
		return true
	case jobWakeSpent:
		c.tellChiefLeadWasntWoken(lead.Handle, sessionID, fmt.Sprintf("its own background jobs woke it %d times in a row", maxLeadJobWakes))
		return true
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), tools.SessionIDContextKey, c.chiefID())
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, JobWakeMessagePrefix+uuid.NewString())
	go func() {
		err := ErrRestarting
		var resp fantasy.ToolResponse
		if !c.admission.draining.Load() {
			resp, err = c.resumeSubagent(ctx, config.AgentOrchestrator, chiefDepth, TaskParams{
				Prompt: leadJobWakePrompt, Resume: lead.Handle, Description: lead.Title, RunInBackground: true,
			}, resumeOptions{jobWake: true}, fantasy.ToolCall{ID: "wake-" + uuid.NewString()})
			if err == nil && resp.IsError {
				err = errors.New(resp.Content)
			}
		}
		c.leadJobWakes.started(sessionID, err)
		if c.onIdle != nil {
			// A notice that came while the wake was starting was skipped.
			c.onIdle(sessionID)
		}
		switch {
		case err == nil:
			slog.Info("Woke a lead for its job", "lead", lead.Handle)
		case retriedLater(err):
		default:
			slog.Warn("A lead's job wake started nothing", "lead", lead.Handle, "error", err)
			c.tellChiefLeadWasntWoken(lead.Handle, sessionID, err.Error())
		}
	}()
	return true
}

func (c *coordinator) tellChiefLeadWasntWoken(handle, leadID, why string) {
	slog.Info("A lead's job notice was left for its chief", "lead", handle, "why", why)
	c.jobEvents.AddChildResult(jobevents.ChildResult{
		CallID: "job-wake-left-" + uuid.NewString(), Kind: jobevents.ResultUpdate, SessionID: c.chiefID(), Source: leadID,
		Text: fmt.Sprintf("- Lead %s's background job left it a notice, but Anvil didn't wake it (%s); resume it with `task` if it should carry on.", handle, why),
		Wake: jobevents.WakeCapped,
	})
}

func retriedLater(err error) bool {
	return errors.Is(err, ErrLeadRunning) || errors.Is(err, ErrRestarting)
}
