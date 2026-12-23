package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

// newLeadFixture is a chief window drilled into the lead fix-env, with
// questions, loaded as on opening it.
func newLeadFixture(t *testing.T, questions ...session.LeadQuestion) *steerFixture {
	t.Helper()
	s := newSteerFixture(t)
	s.host.viewed.label = "Lead: Fix the env leak"
	s.ws.chief = "chief"
	s.host.leads = []session.ChiefLead{
		{SessionID: "msg$$other", Handle: "other"},
		{SessionID: "msg$$child", Handle: "fix-env", Title: "Fix HERDR env leak", Questions: questions},
	}
	s.settle(s.f.Observe(nil))
	return s
}

func TestLeadComposerReadsItsRowFromTheLeadsFeature(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.host.viewed.label = "Lead: Fix the env leak"
	s.ws.chief = "chief"
	s.host.leads = []session.ChiefLead{{SessionID: "msg$$child", Handle: "fix-env", Questions: []session.LeadQuestion{openQuestion(7, "Which path?")}}}
	s.settle(s.f.Observe(nil))
	require.Contains(t, s.footer(120), "answers q7")

	s.host.leads[0].Questions = append(s.host.leads[0].Questions, openQuestion(8, "And the docs?"))
	s.settle(s.f.Observe(leadsChangedMsg{}))
	require.Contains(t, s.footer(120), "answers q8", "it rereads the row once the Leads feature loads")
}

func openQuestion(id int64, body string) session.LeadQuestion {
	return session.LeadQuestion{ID: id, LeadSessionID: "msg$$child", ChiefSessionID: "chief", Body: body, State: session.QuestionOpen}
}

// settle runs cmd and hands the feature the messages it produces, as UI
// would, returning the reports.
func (s *steerFixture) settle(cmd tea.Cmd) []util.InfoMsg {
	var infos []util.InfoMsg
	for _, msg := range cmdMsgs(cmd) {
		if info, ok := msg.(util.InfoMsg); ok {
			infos = append(infos, info)
			continue
		}
		if next, ok := s.f.HandleMsg(msg); ok {
			infos = append(infos, s.settle(next)...)
		}
	}
	return infos
}

// pressSettled presses keys, settling the commands they return.
func (s *steerFixture) pressSettled(keys ...tea.KeyPressMsg) []util.InfoMsg {
	var infos []util.InfoMsg
	for _, k := range keys {
		cmd, _ := s.f.PreemptInput(k)
		infos = append(infos, s.settle(cmd)...)
	}
	return infos
}

func TestLeadComposerDefaultsToAnsweringItsQuestion(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path should I skip?\nMore detail."))

	require.Contains(t, s.footer(120), "answers q7: Which path should I skip?")
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("the windows one")...)
	s.pressSettled(steerEnter)

	require.Equal(t, []answerSent{{7, "the windows one"}}, s.ws.answers)
	require.Empty(t, s.ws.sent, "an answer isn't a steer")
	require.Empty(t, s.f.input.Value())
	require.Contains(t, s.footer(120), "arrives at its next step", "q7's answer is in flight, so the badge returns to next step")
}

func TestAnswerInFlightOffersNoAnswerMode(t *testing.T) {
	t.Parallel()
	q := openQuestion(7, "Which path?")
	q.AnswerSentAt = 100
	s := newLeadFixture(t, q)

	require.NotContains(t, s.footer(120), "q7")
	s.pressSettled(tabKey, interruptKey, interruptKey)
	require.NotContains(t, s.footer(120), "q7", "alt+i cycles next step and interrupt only")
}

func TestInterruptKeyCyclesAnswersNewestFirst(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "older"), openQuestion(8, "newer"))
	s.pressSettled(tabKey)

	hints := []string{}
	for range 5 {
		lines := strings.Split(s.footer(120), "\n")
		hints = append(hints, lines[len(lines)-2])
		s.pressSettled(interruptKey)
	}
	require.Contains(t, hints[0], "answers q8")
	require.Contains(t, hints[1], "answers q7")
	require.Contains(t, hints[2], "arrives at its next step")
	require.Contains(t, hints[3], "cuts off")
	require.Contains(t, hints[4], "answers q8")
}

func TestAnswerModeFallsBackWhenTheChiefAnswersFirst(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("mine")...)

	s.host.leads[1].Questions[0].AnswerSentAt = 100
	s.settle(s.f.Observe(leadsChangedMsg{}))

	require.Contains(t, s.footer(120), "q7 was answered; this will go as a message")
	s.pressSettled(steerEnter)
	require.Empty(t, s.ws.answers)
	require.Equal(t, []steerSent{{"msg$$child", "mine", false}}, s.ws.sent)
}

func TestAnswerModeNeverMovesToAnotherQuestion(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "first"))
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("for seven")...)

	s.host.leads[1].Questions = append(s.host.leads[1].Questions, openQuestion(8, "second"))
	s.settle(s.f.Observe(leadsChangedMsg{}))

	require.Contains(t, s.footer(120), "answers q7")
}

func TestFailedAnswerComesBackToTheInput(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.f.ws = refusingAnswers{s.ws, errors.New("lead unreachable")}
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("late")...)

	infos := s.pressSettled(steerEnter)
	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Equal(t, "Answer not sent: lead unreachable", infos[0].Msg)
	require.Equal(t, "late", s.f.input.Value())
}

func TestARefusedAnswerSaysWhyInTheRefusalsOwnWords(t *testing.T) {
	t.Parallel()
	tests := map[string]struct{ err, want error }{
		"answer in flight":  {err: fmt.Errorf("question q7: %w", session.ErrAnswerInFlight), want: session.ErrAnswerInFlight},
		"question resolved": {err: fmt.Errorf("question q7 is answered: %w", session.ErrQuestionResolved), want: session.ErrQuestionResolved},
		"lead finishing":    {err: agent.ErrLeadFinishing, want: agent.ErrLeadFinishing},
		"lead closed":       {err: fmt.Errorf("answer q7: %w", agent.ErrLeadClosed), want: agent.ErrLeadClosed},
		"chief read-only":   {err: fmt.Errorf("answer q7: %w", session.ErrChiefReadOnly), want: session.ErrChiefReadOnly},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newLeadFixture(t, openQuestion(7, "Which path?"))
			s.f.ws = refusingAnswers{s.ws, tc.err}
			s.pressSettled(tabKey)
			s.pressSettled(typeKeys("late")...)

			infos := s.pressSettled(steerEnter)
			require.Len(t, infos, 1)
			require.Equal(t, "Answer not sent: "+tc.want.Error(), infos[0].Msg)
		})
	}
}

type refusingAnswers struct {
	*steerTestWorkspace
	err error
}

func (r refusingAnswers) AnswerLeadQuestion(context.Context, int64, string) (int64, error) {
	return 0, r.err
}

func TestStoppedLeadForwardsTheMessageToTheChief(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))

	require.Contains(t, s.footer(120), `sends it to the chief as "About fix-env: …"`)
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("why did you stop?")...)
	s.pressSettled(steerEnter)

	require.Equal(t, []agent.QueuedInput{agent.QueuedInput{Text: "About fix-env: why did you stop?"}.AsForward()}, s.host.submitted)
	require.Empty(t, s.ws.sent)
	require.Empty(t, s.f.input.Value())
}

func TestAForwardThatFailsKeepsTheMessage(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		refuse func(*steerTestHost)
		warn   bool
	}{
		"refused at once": {refuse: func(h *steerTestHost) { h.unconsumed = true }},
		"failed later":    {refuse: func(h *steerTestHost) { h.submitErr = "the chief is read-only" }, warn: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newLeadFixture(t)
			s.ws.running["msg$$child"] = false
			s.settle(s.f.Observe(nil))
			tc.refuse(s.host)
			s.pressSettled(tabKey)
			s.pressSettled(typeKeys("why did you stop?")...)

			infos := s.pressSettled(steerEnter)

			require.Equal(t, "why did you stop?", s.f.input.Value())
			if tc.warn {
				require.Len(t, infos, 1)
				require.Equal(t, util.InfoTypeWarn, infos[0].Type)
				require.Contains(t, infos[0].Msg, "the chief is read-only")
			}
		})
	}
}

func TestAFailedAnswerGoesBackToItsLeadsDraft(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.f.ws = refusingAnswers{s.ws, errors.New("lead unreachable")}
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("late")...)
	send, _ := s.f.PreemptInput(steerEnter)

	s.host.viewedChild = "msg$$other"
	s.settle(s.f.Observe(nil))
	s.settle(send)
	s.host.viewedChild = "msg$$child"
	s.settle(s.f.Observe(nil))

	require.Equal(t, "late", s.f.input.Value())
}

func TestAFailedAnswerKeepsANewDraftToo(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.f.ws = refusingAnswers{s.ws, errors.New("lead unreachable")}
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("late")...)
	send, _ := s.f.PreemptInput(steerEnter)
	s.pressSettled(typeKeys("more")...)

	s.settle(send)

	require.Equal(t, "late\n\nmore", s.f.input.Value())
}

func TestStoppedLeadStillAnswersItsQuestion(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))

	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("skip it")...)
	s.pressSettled(steerEnter)
	require.Equal(t, []answerSent{{7, "skip it"}}, s.ws.answers)
	require.Empty(t, s.host.submitted)
}

func TestLeadNeedsASecondEscToCancel(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)

	s.pressSettled(escKey)
	require.Empty(t, s.ws.cancels)
	require.Contains(t, s.footer(120), "Esc again cancels this lead")

	s.f.Observe(cancelTimerExpiredMsg{})
	s.pressSettled(escKey)
	require.Empty(t, s.ws.cancels, "the window ran out, so this press only arms again")

	s.pressSettled(escKey)
	require.Equal(t, []string{"msg$$child"}, s.ws.cancels)
}

func TestOutsideAChiefWindowALeadIsAnyOtherSubagent(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.ws.chief = ""
	s.host.viewedChild = "msg$$elsewhere"
	s.settle(s.f.Observe(nil))
	s.host.viewedChild = "msg$$child"
	s.settle(s.f.Observe(nil))

	require.NotContains(t, s.footer(120), "q7")
	s.pressSettled(escKey)
	require.Equal(t, []string{"msg$$child"}, s.ws.cancels, "one Esc cancels")
}

func TestLeadAddressLineUsesItsTitle(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	first, _, _ := strings.Cut(s.footer(120), "\n")
	require.Contains(t, first, "lead")
	require.Contains(t, first, "Fix HERDR env leak")
}

func TestUsersOwnAnswerShowsAsHisAnswer(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{{ID: "s1", Text: "skip it", From: agent.SteerFromUserAnswer, QuestionID: 7}}
	require.Contains(t, s.queueRow(t, "skip it"), "(your answer) skip it")
}

func TestEnterWhileAnsweredLeadStartsDoesntGoToTheChief(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("skip it")...)
	s.pressSettled(steerEnter)

	require.Contains(t, s.footer(120), "The lead is starting")
	s.pressSettled(typeKeys("and the docs")...)
	infos := s.pressSettled(steerEnter)
	require.Empty(t, s.host.submitted, "the lead is starting, so this isn't for the chief")
	require.Empty(t, infos, "a toast would be lost under the answer's")
	require.Contains(t, s.footer(120), "The lead is starting; send again in a moment. Your message is kept.")
	require.Equal(t, "and the docs", s.f.input.Value())

	s.ws.running["msg$$child"] = true
	s.host.leads[1].Questions[0].AnswerSentAt = 100
	s.settle(s.f.Observe(pubsub.Event[agent.SubagentCallChanged]{Payload: agent.SubagentCallChanged{SessionID: "msg$$child", State: session.SubagentCallRunning}}))
	s.pressSettled(steerEnter)
	require.Equal(t, []steerSent{{"msg$$child", "and the docs", false}}, s.ws.sent)

	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(pubsub.Event[agent.SubagentCallChanged]{Payload: agent.SubagentCallChanged{SessionID: "msg$$child", State: session.SubagentCallCompleted}}))
	require.Contains(t, s.footer(120), "Stopped. Enter sends it to the chief", "the nudge was for the start that's over")
	s.pressSettled(typeKeys("why stop?")...)
	s.pressSettled(steerEnter)
	require.Equal(t, []agent.QueuedInput{agent.QueuedInput{Text: "About fix-env: why stop?"}.AsForward()}, s.host.submitted, "once it has run, a stopped lead forwards again")
}

func TestLeadSteerToastsNameTheLead(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		lead bool
		keys []tea.KeyPressMsg
		want string
	}{
		"lead next step":     {lead: true, want: "Message queued for the lead's next step"},
		"lead interrupt":     {lead: true, keys: []tea.KeyPressMsg{interruptKey}, want: "Interrupting the lead with your message"},
		"subagent next step": {want: "Message queued for the subagent's next step"},
		"subagent interrupt": {keys: []tea.KeyPressMsg{interruptKey}, want: "Interrupting subagent with your message"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSteerFixture(t)
			if tc.lead {
				s = newLeadFixture(t)
			}
			s.pressSettled(tabKey)
			s.pressSettled(tc.keys...)
			s.pressSettled(typeKeys("go on")...)
			infos := s.pressSettled(steerEnter)
			require.Len(t, infos, 1)
			require.Equal(t, tc.want, infos[0].Msg)
		})
	}
}

func TestASubmitWhoseRunIsRefusedReportsItsFailure(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.ws.runErr = errors.New("refused")
	type failed struct{ reason string }

	cmd, consumed := uiHost{f.u}.SubmitInputOr(agent.QueuedInput{Text: "hello"}, func(reason string) tea.Msg { return failed{reason} })

	require.True(t, consumed)
	var got []tea.Msg
	for _, msg := range cmdMsgs(cmd) {
		if done, ok := msg.(sendDoneMsg); ok {
			msg = done.inner
		}
		if _, ok := msg.(util.InfoMsg); ok || msg == (failed{"refused"}) {
			got = append(got, msg)
		}
	}
	require.Equal(t, []tea.Msg{failed{"refused"}}, got, "in place of the error toast")
}

func TestALeadsFooterShowsTheWayBack(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	require.Contains(t, s.footer(200), "tab message • esc cancel lead • ← back")

	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))
	require.Contains(t, s.footer(200), "tab message • ← back")

	s.pressSettled(tabKey)
	require.Contains(t, s.footer(200), "tab chat • esc leave", "← moves the cursor while typing")
	require.NotContains(t, s.footer(200), "← back")
}

func TestEscOnAStoppedLeadSaysLead(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))

	infos := s.pressSettled(escKey)

	require.Len(t, infos, 1)
	require.Equal(t, "This lead isn't running. Go back with ← to cancel the chief's turn.", infos[0].Msg)
}

func TestOutsideAChiefWindowTheFooterOffersNoWayBack(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	require.NotContains(t, s.footer(200), "← back")
}

func TestAnAnswerReturnedBeforeALoadSawItOffersTheQuestionAgain(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("the windows one")...)
	s.pressSettled(steerEnter)
	require.NotContains(t, s.footer(120), "answers q7")

	// The answer never reached the lead and was handed back before any load
	// showed it in flight.
	s.settle(s.f.Observe(leadsChangedMsg{}))

	require.Contains(t, s.footer(120), "answers q7", "the question is open again")
}

func TestAnAnswerSeenInFlightThenReturnedIsOfferedAgain(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("the windows one")...)
	s.pressSettled(steerEnter)

	s.host.leads[1].Questions[0].AnswerSentAt = 501
	s.settle(s.f.Observe(leadsChangedMsg{}))
	s.host.leads[1].Questions[0].AnswerSentAt = 0
	s.settle(s.f.Observe(leadsChangedMsg{}))

	require.Contains(t, s.footer(120), "answers q7", "once handed back, it's offered again")
}

func TestAnAnswerTheLeadReadIsForgotten(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.pressSettled(tabKey)
	s.pressSettled(typeKeys("the windows one")...)
	s.pressSettled(steerEnter)
	s.host.leads[1].Questions[0].AnswerSentAt = 501
	s.settle(s.f.Observe(leadsChangedMsg{}))
	require.Contains(t, s.f.answering, int64(7))

	s.host.leads[1].Questions = nil // Answered, so no longer listed.
	s.settle(s.f.Observe(leadsChangedMsg{}))

	require.NotContains(t, s.f.answering, int64(7))
}

func TestASubagentThatIsntALeadIsAnyOtherInTheChiefWindow(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	s.ws.running["msg$$plain"] = true
	s.host.viewedChild = "msg$$plain"
	s.host.viewed.label = "Fixer: Add rollback"
	s.settle(s.f.Observe(nil))

	require.Contains(t, s.footer(120), "Message this subagent")
	s.pressSettled(escKey)
	require.Equal(t, []string{"msg$$plain"}, s.ws.cancels, "one Esc cancels")
}

func TestLeadComposerAddressesTheLead(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	require.Equal(t, " →  Message this lead", s.footerLines(120)[1])
}

func TestAStartingLeadSeenWorkingStopsSayingItsStarting(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))
	s.pressSettled(tabKey)
	s.f.PreemptInput(tea.PasteMsg{Content: "skip it"})
	s.pressSettled(steerEnter)
	s.host.leads[1].Questions[0].AnswerSentAt = 501

	s.settle(s.f.Observe(leadsChangedMsg{}))
	require.Contains(t, s.footer(120), "The lead is starting", "a row loaded before it started")

	s.host.leads[1].Running = true
	s.settle(s.f.Observe(leadsChangedMsg{}))
	require.NotContains(t, s.footer(120), "The lead is starting")
}

func TestAFailedAnswerToAStoppedLeadOffersTheQuestionAgain(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))
	s.f.ws = refusingAnswers{s.ws, errors.New("lead unreachable")}
	s.pressSettled(tabKey)
	s.f.PreemptInput(tea.PasteMsg{Content: "late"})
	s.pressSettled(steerEnter)

	hint := func() string { lines := s.footerLines(120); return lines[len(lines)-2] }
	require.Equal(t, "  ↳ answers q7: Which path? (resumes the lead)", hint(), "the returned text is still an answer")
	require.Equal(t, "late", s.f.input.Value())
}

func TestAFailedAnswerNoLongerHoldsTheLeadAsStarting(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t, openQuestion(7, "Which path?"))
	s.ws.running["msg$$child"] = false
	s.settle(s.f.Observe(nil))
	s.f.ws = refusingAnswers{s.ws, errors.New("lead unreachable")}
	s.pressSettled(tabKey)
	s.f.PreemptInput(tea.PasteMsg{Content: "go left"})
	s.pressSettled(steerEnter)

	// Nothing resumed the lead, so a message sent as one reaches the chief.
	s.pressSettled(interruptKey)
	s.pressSettled(steerEnter)

	require.Equal(t, []agent.QueuedInput{agent.QueuedInput{Text: "About fix-env: go left"}.AsForward()}, s.host.submitted)
}

func TestOnlyThisLeadsSettledAnswersAreForgotten(t *testing.T) {
	t.Parallel()
	s := newLeadFixture(t)
	other := answerInFlight{child: "msg$$other", sentAt: 9}
	sending := answerInFlight{child: "msg$$child"}
	// Map order is random, so repeating the load makes every order likely.
	for range 20 {
		s.f.answering = map[int64]answerInFlight{
			1: other,
			2: sending,
			3: {child: "msg$$child", sentAt: 501}, // Read, so no longer listed.
		}
		s.settle(s.f.Observe(leadsChangedMsg{}))
		require.Equal(t, map[int64]answerInFlight{1: other, 2: sending}, s.f.answering)
	}
}
