package model

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// subagentSteerLeads is what the composer's lead parts need from the
// workspace. Outside the chief window ChiefSessionID is "", and no
// subagent is a lead.
type subagentSteerLeads interface {
	ChiefSessionID() string
	AnswerLeadQuestion(ctx context.Context, id int64, text string) (int64, error)
}

// steerAnswerSentMsg reports how answering question from child's composer
// went.
type steerAnswerSentMsg struct {
	child    string
	question int64
	text     string
	// sentAt is the answer_sent_at it went with.
	sentAt int64
	err    error
}

// answerInFlight is an answer sent from the composer: its lead's
// session, and the answer_sent_at it went with, or 0 while it's being
// sent.
type answerInFlight struct {
	child  string
	sentAt int64
}

// applyLead reads the synced subagent's lead row from the Leads feature,
// leaving out the questions answered from here, and re-derives the
// delivery mode from its questions.
func (f *subagentSteer) applyLead() {
	f.lead = nil
	if lead, ok := f.host.ChiefLead(f.child); ok && f.child != "" && f.ws.ChiefSessionID() != "" {
		f.forgetAnswered(f.child, lead.Questions)
		lead.Questions = slices.DeleteFunc(slices.Clone(lead.Questions), func(q session.LeadQuestion) bool {
			_, answering := f.answering[q.ID]
			return answering
		})
		f.lead = &lead
	}
	if f.lead != nil && f.lead.Display == session.LeadWorking {
		f.starting = ""
	}
	f.input.Placeholder = "Message this subagent"
	if f.lead != nil {
		f.input.Placeholder = "Message this lead"
	}
	f.modes.refresh(f.currentModes(), f.input.Value() != "")
}

// forgetAnswered forgets the answers sent from here to child whose
// question in qs, its open and proposed questions, no longer has them in
// flight: handed back, replaced by a later answer, or read, which leaves
// the question out of qs. An answer still being sent has no send time
// yet, so it's kept.
func (f *subagentSteer) forgetAnswered(child string, qs []session.LeadQuestion) {
	for id, sent := range f.answering {
		if sent.child != child || sent.sentAt == 0 {
			continue
		}
		i := slices.IndexFunc(qs, func(q session.LeadQuestion) bool { return q.ID == id })
		if i < 0 || qs[i].AnswerSentAt != sent.sentAt {
			delete(f.answering, id)
		}
	}
}

// answerable lists the synced lead's questions the user can answer: open
// or proposed, with no answer in flight.
func (f *subagentSteer) answerable() []session.LeadQuestion {
	if f.lead == nil {
		return nil
	}
	var qs []session.LeadQuestion
	for _, q := range f.lead.Questions {
		if q.AnswerSentAt == 0 {
			qs = append(qs, q)
		}
	}
	return qs
}

// answer sends text as the answer to question, as if the chief had. The
// question leaves the modes at once, so the badge can't offer it twice.
func (f *subagentSteer) answer(child string, question int64, text string) tea.Cmd {
	if !f.ws.AgentSubagentRunning(child) {
		f.starting = child
		f.nudged = false
	}
	f.answering[question] = answerInFlight{child: child}
	lead := *f.lead
	lead.Questions = slices.DeleteFunc(slices.Clone(lead.Questions), func(q session.LeadQuestion) bool { return q.ID == question })
	f.lead = &lead
	f.input.Reset()
	f.modes.reset(f.currentModes())
	return func() tea.Msg {
		sentAt, err := f.ws.AnswerLeadQuestion(context.Background(), question, text)
		return steerAnswerSentMsg{child: child, question: question, text: text, sentAt: sentAt, err: err}
	}
}

// answerSent reports the answer, and on failure puts its text back in its
// lead's draft and offers the question again.
func (f *subagentSteer) answerSent(msg steerAnswerSentMsg) tea.Cmd {
	if msg.err == nil {
		// The rows loaded so far may predate the send, so they're left for
		// the next load to settle.
		f.answering[msg.question] = answerInFlight{child: msg.child, sentAt: msg.sentAt}
		return util.ReportInfo(fmt.Sprintf("Answered q%d", msg.question))
	}
	delete(f.answering, msg.question)
	if f.starting == msg.child {
		f.starting = ""
	}
	f.restoreDraft(msg.child, msg.text)
	if msg.child == f.child {
		f.applyLead()
		// The text is an answer, so Enter should answer it again rather
		// than send it as a message.
		answer := steerMode{kind: steerAnswer, question: msg.question}
		if slices.Contains(f.currentModes(), answer) {
			f.modes = steerModeState{mode: answer, chosen: true}
		}
	}
	return util.ReportWarn("Answer not sent: " + answerRefusal(msg.err))
}

// restoreDraft puts text that wasn't sent back at the top of child's
// draft, above anything typed since.
func (f *subagentSteer) restoreDraft(child, text string) {
	if child != f.child {
		f.drafts[child] = strings.TrimSpace(text + "\n\n" + f.drafts[child])
		return
	}
	f.input.SetValue(strings.TrimSpace(text + "\n\n" + f.input.Value()))
}

// answerRefusals are the refusals of an answer written for the user, whose
// own message says why without the wrapping.
var answerRefusals = []error{
	session.ErrAnswerInFlight, session.ErrQuestionResolved, session.ErrChiefReadOnly,
	agent.ErrLeadFinishing, agent.ErrLeadClosed,
}

// answerRefusal is why an answer failed with err, as the user reads it.
func answerRefusal(err error) string {
	for _, refusal := range answerRefusals {
		if errors.Is(err, refusal) {
			return refusal.Error()
		}
	}
	return err.Error()
}

// steerForwardFailedMsg reports that text, forwarded to the chief from
// child's composer, wasn't sent, and why.
type steerForwardFailedMsg struct {
	child, text, reason string
}

// forwardToChief queues text for the chief about the stopped lead, like
// any prompt to the chief, since the chief is who resumes leads. Text the
// chief window doesn't send stays in, or comes back to, the draft.
func (f *subagentSteer) forwardToChief(child, text string) tea.Cmd {
	cmd, consumed := f.host.SubmitInputOr(agent.QueuedInput{Text: "About " + f.lead.Handle + ": " + text, Forwarded: true}, func(reason string) tea.Msg {
		return steerForwardFailedMsg{child: child, text: text, reason: reason}
	})
	if consumed {
		f.input.Reset()
		f.modes.reset(f.currentModes())
	}
	return cmd
}

func (f *subagentSteer) forwardFailed(msg steerForwardFailedMsg) tea.Cmd {
	f.restoreDraft(msg.child, msg.text)
	return util.ReportWarn("Message not sent to the chief: " + msg.reason)
}
