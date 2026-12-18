package apiserver_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestQuestionAnswerRefusals(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	own, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Now())
	require.NoError(t, err)
	otherChief, err := h.f.Sessions.Create(h.f.Context, "another chief", "/work")
	require.NoError(t, err)
	otherLead, err := h.f.Sessions.CreateTaskSession(h.f.Context, "msg-9$$call-9", otherChief.ID, "Elsewhere")
	require.NoError(t, err)
	_, err = h.f.Sessions.CreateLeadSubagent(h.f.Context, session.Subagent{
		SessionID: otherLead.ID, ParentSessionID: otherChief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: otherChief.ID}, session.SubagentCall{ID: otherLead.ID + "-start", SessionID: otherLead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	others, err := h.f.Sessions.CreateQuestion(h.f.Context, otherLead.ID, "Which repo?", time.Now())
	require.NoError(t, err)
	answer := func(id int64) error {
		_, err := h.client("gui").Call(t.Context(), "question.answer", map[string]any{"id": id, "text": "main"}, nil)
		return err
	}

	require.ErrorContains(t, answer(own.ID+100), "no such question")
	requireReason(t, answer(others.ID), api.ReasonWrongEndpoint)
	err = answer(own.ID)
	require.ErrorContains(t, err, "can't be resumed", "the fixture's lead can't take an answer, and that failure reaches the caller")
}

func TestAnAnswerIsPublishedBeforeTheCallReturns(t *testing.T) {
	// The fixture configures no lead agent, so one named lead stands in.
	f := branchfixture.New(t, branchfixture.WithAgents("lead"))
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	h := serveFixture(t, f, func(s *apiserver.Server) { apiserver.TreatPeersAs(s, false) }, chief.ID)
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Fix the leak")
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
		Provider: "anthropic", Model: "claude-local",
	}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	q, err := f.Sessions.CreateQuestion(f.Context, lead.ID, "Which branch?", time.Now())
	require.NoError(t, err)
	f.Provider.Enqueue(branchfixture.Response{Text: "On it."})
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")

	var res struct {
		AnswerSentAt int64 `json:"answer_sent_at"`
	}
	cursor, err := c.Call(t.Context(), "question.answer", map[string]any{"id": q.ID, "text": "main"}, &res)
	require.NoError(t, err)

	require.NotZero(t, res.AnswerSentAt)
	got := until(t, events, func(ev api.Event) bool { return seqOf(t, ev.Seq) >= seqOf(t, cursor) })
	var answered *api.Question
	for _, ev := range got {
		if ev.Type == api.EventLeadQuestionChanged && ev.Key == fmt.Sprintf("question:%d", q.ID) {
			answered = &api.Question{}
			require.NoError(t, json.Unmarshal(ev.Data, answered))
		}
	}
	require.NotNil(t, answered, "the call's cursor covers its answer")
	require.Equal(t, "main", answered.Answer)
	require.Equal(t, res.AnswerSentAt, answered.AnswerSentAt)
}

func TestLeadCloseReportsWhyItCant(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	_, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Now())
	require.NoError(t, err)
	c := h.client("gui")

	_, err = c.Call(t.Context(), "lead.close", map[string]any{"session_id": leadID}, nil)
	require.ErrorContains(t, err, "has questions waiting")
	_, err = c.Call(t.Context(), "lead.close", map[string]any{"session_id": "nope"}, nil)
	requireReason(t, err, api.ReasonNotFound)
}

func TestQuestionListNeedsAPositiveLimit(t *testing.T) {
	h := startChief(t)
	c := h.client("gui")

	_, err := c.Call(t.Context(), "question.list", map[string]any{"limit": 0}, nil)
	requireReason(t, err, api.ReasonBadRequest)
	_, err = c.Call(t.Context(), "question.list", map[string]any{"limit": 1}, nil)
	require.NoError(t, err)
}

func TestQuestionListRefusesUnknownFilters(t *testing.T) {
	h := startChief(t)
	c := h.client("gui")

	_, err := c.Call(t.Context(), "question.list", map[string]any{"limit": 1, "chief_verdict": "answer"}, nil)
	requireReason(t, err, api.ReasonBadRequest)
	_, err = c.Call(t.Context(), "question.list", map[string]any{"limit": 1, "state": "closed"}, nil)
	requireReason(t, err, api.ReasonBadRequest)
}
