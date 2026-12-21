package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

var filedAskID = regexp.MustCompile(`Filed ask q(\d+)`)

func (f *leadQuestionFixture) fileAsk(t *testing.T, body, proposal string) int64 {
	t.Helper()
	input := map[string]string{"body": body}
	if proposal != "" {
		input["proposal"] = proposal
	}
	resp := f.chiefTool(t, QuestionAskToolName, input)
	require.False(t, resp.IsError, resp.Content)
	m := filedAskID.FindStringSubmatch(resp.Content)
	require.NotNil(t, m, resp.Content)
	id, err := strconv.ParseInt(m[1], 10, 64)
	require.NoError(t, err)
	return id
}

func TestTheChiefFilesAnAskThatNeverComesBackAsANotice(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	id := f.fileAsk(t, "Tag v0.1.1?\n\nThe release notes are ready.", "Yes, after CI.")

	q := f.question(t, id)
	require.True(t, q.IsChiefAsk())
	require.Equal(t, session.QuestionProposed, q.State)
	require.Equal(t, "Yes, after CI.", q.Proposal)
	f.c.recoverQuestions(t.Context())
	require.False(t, f.store.HasChildResult(questionNoticeID(id)), "recovery leaves an ask alone")
	resp := f.chiefTool(t, QuestionAskToolName, map[string]string{"body": " "})
	require.True(t, resp.IsError)
}

func TestOnlyTheChiefFilesAsks(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	resp := runTool(t, f.roleTool(t, config.AgentOrchestrator, chiefDepth, QuestionAskToolName), f.leadID, map[string]string{"body": "Tag it?"})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "Only the chief")
}

func TestTheChiefResolvesItsOwnAsksWithoutALead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	answered := f.fileAsk(t, "Tag v0.1.1?", "")
	dismissed := f.fileAsk(t, "Nudge the reviewer?", "")
	ref := func(id int64) string { return fmt.Sprintf("q%d", id) }

	resp := f.chiefTool(t, QuestionProposeToolName, map[string]string{"id": ref(answered), "text": "Yes."})
	require.True(t, resp.IsError, "asks aren't edited")
	require.Contains(t, resp.Content, "file a new one")
	require.Empty(t, f.question(t, answered).Proposal)

	resp = f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": ref(answered), "text": "He said yes in chat."})
	require.False(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "answered and has left his queue")
	resp = f.chiefTool(t, QuestionDismissToolName, map[string]string{"id": ref(dismissed), "reason": "Merged already."})
	require.False(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "dismissed and has left his queue")

	got := f.question(t, answered)
	require.Equal(t, session.QuestionAnswered, got.State)
	require.Equal(t, "He said yes in chat.", got.Answer)
	require.Equal(t, session.ChiefVerdictNone, got.ChiefVerdict, "an ask never shows as chief-handled")
	got = f.question(t, dismissed)
	require.Equal(t, session.QuestionDismissed, got.State)
	require.Equal(t, "Merged already.", got.Answer)

	resp = f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": ref(answered), "text": "Again."})
	require.False(t, resp.IsError, "answering a resolved ask succeeds quietly")
	require.Contains(t, resp.Content, "already resolved")
	require.Equal(t, "He said yes in chat.", f.question(t, answered).Answer)
	require.Zero(t, f.c.background.count(), "no lead was resumed")
}

func TestTheUsersAnswerToAnAskReachesTheChiefAsATurn(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Tag v0.1.1?\n\nThe notes are ready.", "Yes.")

	turnID, err := f.c.AnswerChiefAsk(t.Context(), id, "Yes, tag it.")
	require.NoError(t, err)
	require.NotEmpty(t, turnID)
	got := f.question(t, id)
	require.Equal(t, session.QuestionAnswered, got.State)
	require.Equal(t, "Yes, tag it.", got.Answer)

	turnID, err = f.c.AnswerChiefAsk(t.Context(), id, "Actually, wait.")
	require.NoError(t, err, "an answer to a resolved ask is still delivered")
	require.NotEmpty(t, turnID)
	require.Equal(t, "Yes, tag it.", f.question(t, id).Answer)
}

func TestAQueuedAnswerClosesTheAskWhenItsTurnStarts(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Tag v0.1.1?", "")
	f.c.admission.startDrain()

	turnID, err := f.c.AnswerChiefAsk(t.Context(), id, "yes")

	require.NoError(t, err)
	require.NotEmpty(t, turnID)
	require.Equal(t, session.QuestionOpen, f.question(t, id).State, "a queued turn can still be removed")
	f.c.admission.endDrain()
	f.eventuallyState(t, id, session.QuestionAnswered)
	require.Equal(t, "yes", f.question(t, id).Answer)
}

func TestARemovedAnswerTurnLeavesTheAskOpen(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Tag v0.1.1?", "")
	f.c.admission.startDrain()
	_, err := f.c.AnswerChiefAsk(t.Context(), id, "yes")
	require.NoError(t, err)
	items := f.c.QueuedItems(f.chief.ID)
	require.Len(t, items, 1)

	_, err = f.c.RemoveQueued(f.chief.ID, items[0].ID)
	require.NoError(t, err)
	f.c.admission.endDrain()

	require.Equal(t, 0, countAskTurns(f.c), "the drop forgot the answer turn")
	require.Equal(t, session.QuestionOpen, f.question(t, id).State)
}

func countAskTurns(c *coordinator) int {
	n := 0
	c.askTurns.Range(func(any, any) bool { n++; return true })
	return n
}

func TestACarriedAnswerTurnClosesTheAsk(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Tag v0.1.1?", "")
	f.c.admission.startDrain()
	t.Cleanup(f.c.admission.endDrain)
	_, err := f.c.AnswerChiefAsk(t.Context(), id, "yes")
	require.NoError(t, err)

	f.c.admission.dropCarried(f.c.admission.queuedPrompts(true))

	require.Equal(t, session.QuestionAnswered, f.question(t, id).State, "closed before the drain goes on to exec")
}

func TestAnAnswerTurnClosesItsAskWhateverObservesTurns(t *testing.T) {
	t.Parallel()
	for name, observer := range map[string]func(TurnEvent){"no observer": nil, "a client's observer": func(TurnEvent) {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			heard := make(chan TurnEvent, 16)
			if observer != nil {
				f.c.SetTurnObserver(func(ev TurnEvent) { heard <- ev })
			} else {
				f.c.SetTurnObserver(nil)
			}
			id := f.fileAsk(t, "Tag v0.1.1?", "")
			f.c.admission.startDrain()
			turnID, err := f.c.AnswerChiefAsk(t.Context(), id, "yes")
			require.NoError(t, err)

			f.c.admission.endDrain()

			f.eventuallyState(t, id, session.QuestionAnswered)
			if observer != nil {
				require.Eventually(t, func() bool {
					select {
					case ev := <-heard:
						return ev.TurnID == turnID
					default:
						return false
					}
				}, 5*time.Second, time.Millisecond, "the client still hears turns")
			}
		})
	}
}

func TestTheUserDismissesAnAskWithoutWakingTheChief(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Nudge the reviewer?", "")

	require.NoError(t, f.c.DismissChiefAsk(t.Context(), id))

	require.Equal(t, session.QuestionDismissed, f.question(t, id).State)
	results, _, _ := f.store.ClaimNotices(f.chief.ID, 5, nil)
	var update jobevents.ChildResult
	for _, r := range results {
		if r.Kind == jobevents.ResultUpdate {
			update = r
		}
	}
	require.Equal(t, fmt.Sprintf("- You dismissed ask q%d: Nudge the reviewer?", id), update.Text)
	require.Equal(t, jobevents.WakeNever, update.Wake)

	require.NoError(t, f.c.DismissChiefAsk(t.Context(), id), "a second dismissal is quiet")
	again, _, _ := f.store.ClaimNotices(f.chief.ID, 5, nil)
	require.Empty(t, again, "and tells the chief nothing new")
}

func TestDismissingAnAskWithoutANoticeStoreStillDismissesIt(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Nudge the reviewer?", "")
	f.c.jobEvents = nil

	require.NoError(t, f.c.DismissChiefAsk(t.Context(), id))

	require.Equal(t, session.QuestionDismissed, f.question(t, id).State)
}

func TestARefusedAnswerTurnLeavesTheAskOpen(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Tag v0.1.1?", "")
	f.c.admission.queuedPrompts(true)

	_, err := f.c.AnswerChiefAsk(t.Context(), id, "yes")

	require.ErrorIs(t, err, ErrRefusedForRestart)
	require.Equal(t, session.QuestionOpen, f.question(t, id).State, "his answer never reached the chief, so the ask stays in his queue")
}

func TestAnAskCantBeAnsweredAsALeadsQuestion(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Tag v0.1.1?", "")

	_, err := f.c.AnswerLeadQuestion(t.Context(), id, "yes")

	require.ErrorIs(t, err, session.ErrQuestionNotFound)
	require.Equal(t, session.QuestionOpen, f.question(t, id).State)
}

func TestUserAskCallsRefuseALeadsQuestion(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")

	_, err := f.c.AnswerChiefAsk(t.Context(), id, "main")
	require.ErrorIs(t, err, session.ErrQuestionNotFound)
	require.ErrorIs(t, f.c.DismissChiefAsk(t.Context(), id), session.ErrQuestionNotFound)
	require.Equal(t, session.QuestionOpen, f.question(t, id).State)
}

func TestLeadListShowsEachOpenAsksAgeAndProposal(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	proposed, err := f.questions.CreateChiefAsk(t.Context(), f.chief.ID, "Tag v0.1.1?\n\nThe notes are ready.", "Yes, after CI.", time.Now().Add(-90*time.Minute))
	require.NoError(t, err)
	open, err := f.questions.CreateChiefAsk(t.Context(), f.chief.ID, "Nudge the reviewer?", "", time.Now().Add(-5*time.Minute))
	require.NoError(t, err)

	got := f.leadTool(t, LeadListToolName, map[string]any{})

	require.Contains(t, got, fmt.Sprintf("Your open asks:\n  q%d proposed for 1h30m0s: Tag v0.1.1?\n    you proposed: Yes, after CI.\n  q%d open for 5m0s: Nudge the reviewer?\n\n", proposed.ID, open.ID))
}

type failingAskResolve struct{ session.Service }

func (failingAskResolve) ResolveChiefAsk(context.Context, int64, bool, string, time.Time) (bool, error) {
	return false, errors.New("database is locked")
}

func TestAFailedCloseOfAnAnsweredAskIsLogged(t *testing.T) {
	logs := captureLogs(t)
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Tag v0.1.1?", "")
	f.c.sessions = failingAskResolve{f.c.sessions}

	f.c.closeAnswered(askAnswer{ask: f.question(t, id), text: "yes"})

	require.Contains(t, logs.String(), "Failed to close an answered ask")
}
