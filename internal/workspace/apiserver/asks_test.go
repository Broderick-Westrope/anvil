package apiserver_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestTheSnapshotCarriesTheChiefsOpenAsks(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	ask, err := h.f.Sessions.CreateChiefAsk(h.f.Context, h.chiefID, "Tag v0.1.1?", "Yes.", time.Now())
	require.NoError(t, err)
	_, err = h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Now())
	require.NoError(t, err)

	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })

	var snap api.Snapshot
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &snap))
	asks := snap.Scopes[api.ScopeGlobal].Asks
	require.Len(t, asks, 1)
	require.Equal(t, ask.ID, asks[0].QuestionID)
	require.Equal(t, h.chiefID, asks[0].LeadID, "an ask's lead is its chief")
	require.Equal(t, "Yes.", asks[0].Proposal)
}

func TestAnsweringAnAskSubmitsAChiefTurn(t *testing.T) {
	h := startChief(t)
	ask, err := h.f.Sessions.CreateChiefAsk(h.f.Context, h.chiefID, "Tag v0.1.1?", "", time.Now())
	require.NoError(t, err)
	c := h.client("gui")
	events := stream(t, c, []string{api.SessionScope(h.chiefID)}, "")
	h.f.Provider.Enqueue(branchfixtureText("Tagging."))

	var res struct {
		TurnID string `json:"turn_id"`
	}
	_, err = c.Call(t.Context(), "question.answer", map[string]any{"id": ask.ID, "text": "yes"}, &res)
	require.NoError(t, err)

	require.NotEmpty(t, res.TurnID)
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventTurnFinished && turnID(t, ev) == res.TurnID })
	q, err := h.f.Sessions.GetQuestion(h.f.Context, ask.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionAnswered, q.State)
	stored, err := h.f.Messages.List(h.f.Context, h.chiefID)
	require.NoError(t, err)
	require.NotEmpty(t, stored)
	require.Equal(t, fmt.Sprintf("About @chief (answer to ask q%d): Tag v0.1.1?\n\nyes", ask.ID), stored[0].Content().Text)
}

func TestDismissingAnAsk(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	ask, err := h.f.Sessions.CreateChiefAsk(h.f.Context, h.chiefID, "Nudge the reviewer?", "", time.Now())
	require.NoError(t, err)
	leadQuestion, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Now())
	require.NoError(t, err)
	c := h.client("gui")
	dismiss := func(id int64) error {
		_, err := c.Call(t.Context(), "question.dismiss", map[string]any{"id": id}, nil)
		return err
	}

	require.NoError(t, dismiss(ask.ID))
	requireReason(t, dismiss(leadQuestion.ID), api.ReasonNotFound)
	requireReason(t, dismiss(ask.ID+100), api.ReasonNotFound)

	q, err := h.f.Sessions.GetQuestion(h.f.Context, ask.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionDismissed, q.State)
	q, err = h.f.Sessions.GetQuestion(h.f.Context, leadQuestion.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionOpen, q.State)
}

func TestAnEmptyAnswerLeavesAnAskOpen(t *testing.T) {
	h := startChief(t)
	ask, err := h.f.Sessions.CreateChiefAsk(h.f.Context, h.chiefID, "Tag v0.1.1?", "", time.Now())
	require.NoError(t, err)

	_, err = h.client("gui").Call(t.Context(), "question.answer", map[string]any{"id": ask.ID, "text": "  "}, nil)

	requireReason(t, err, api.ReasonBadRequest)
	q, err := h.f.Sessions.GetQuestion(h.f.Context, ask.ID)
	require.NoError(t, err)
	require.Equal(t, session.QuestionOpen, q.State)
}
