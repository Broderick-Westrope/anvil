package apiserver_test

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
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

func TestLeadCloseReportsWhyItCant(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	_, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Now())
	require.NoError(t, err)
	c := h.client("gui")

	_, err = c.Call(t.Context(), "lead.close", map[string]any{"session_id": leadID}, nil)
	require.ErrorContains(t, err, "has questions waiting")
	_, err = c.Call(t.Context(), "lead.close", map[string]any{"session_id": "nope"}, nil)
	require.ErrorContains(t, err, "no such lead")
}

func TestQuestionListNeedsAPositiveLimit(t *testing.T) {
	h := startChief(t)
	c := h.client("gui")

	_, err := c.Call(t.Context(), "question.list", map[string]any{"limit": 0}, nil)
	requireReason(t, err, api.ReasonBadRequest)
	_, err = c.Call(t.Context(), "question.list", map[string]any{"limit": 1}, nil)
	require.NoError(t, err)
}
