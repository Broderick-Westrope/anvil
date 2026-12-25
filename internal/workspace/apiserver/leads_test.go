package apiserver_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func chiefWithLead(t *testing.T, h *harness) (string, string) {
	t.Helper()
	f := h.f
	require.NotEmpty(t, h.chiefID, "start the harness with startChief")
	chief := struct{ ID string }{h.chiefID}
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Fix the leak")
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	require.NoError(t, f.Sessions.CreateSubagentCall(f.Context, session.SubagentCall{
		ID: "msg-1$$call-1", SessionID: lead.ID, Kind: session.SubagentCallNew, Background: true,
		State: session.SubagentCallCompleted,
	}))
	_, err = f.Conn.ExecContext(f.Context, "UPDATE subagent_calls SET finished_at = ? WHERE id = ?", time.Now().Add(-time.Minute).Unix(), "msg-1$$call-1")
	require.NoError(t, err)
	return chief.ID, lead.ID
}

func TestLeadListReturnsTheChiefsLeads(t *testing.T) {
	h := startChief(t)
	chiefID, leadID := chiefWithLead(t, h)

	var leads []api.Lead
	_, err := h.client("gui").Call(t.Context(), "lead.list", map[string]any{}, &leads)
	require.NoError(t, err)

	require.Len(t, leads, 1)
	require.Equal(t, leadID, leads[0].SessionID)
	require.Equal(t, chiefID, leads[0].ChiefSessionID)
	require.Equal(t, "Fix the leak", leads[0].Title)
	require.Equal(t, string(session.LeadDone), leads[0].DisplayState)
	require.True(t, leads[0].Unseen)
}

func TestTheGlobalSnapshotCarriesLeads(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)

	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })

	var snap api.Snapshot
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &snap))
	leads := snap.Scopes[api.ScopeGlobal].Leads
	require.Len(t, leads, 1)
	require.Equal(t, leadID, leads[0].SessionID)
}

func TestMarkingALeadViewedPublishesItSeen(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")

	cursor, err := c.Call(t.Context(), "lead.mark_viewed", map[string]any{"session_id": leadID}, nil)
	require.NoError(t, err)

	got := until(t, events, func(ev api.Event) bool { return seqOf(t, ev.Seq) >= seqOf(t, cursor) })
	seen := false
	for _, ev := range got {
		if ev.Type != api.EventLeadChanged {
			continue
		}
		var l api.Lead
		require.NoError(t, json.Unmarshal(ev.Data, &l))
		seen = seen || (l.SessionID == leadID && !l.Unseen && l.ViewedAt != 0)
	}
	require.True(t, seen, "the call's cursor covers the lead it marked seen")
}

func TestLeadCallsAtAnEndpointWithoutTheChief(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	calls := map[string]map[string]any{
		"lead.close":       {"session_id": "lead"},
		"lead.message":     {"session_id": "lead", "text": "x"},
		"question.answer":  {"id": 1, "text": "x"},
		"question.dismiss": {"id": 1},
		"lead.mark_viewed": {"session_id": "lead"},
		"lead.artifacts":   {"session_id": "lead"},
	}
	for method, params := range calls {
		t.Run(method, func(t *testing.T) {
			_, err := c.Call(t.Context(), method, params, nil)

			requireReason(t, err, api.ReasonWrongEndpoint)
		})
	}
}

func TestLeadMessageForwardsAStoppedLeadsTextToTheChief(t *testing.T) {
	h := startChief(t)
	chiefID, leadID := chiefWithLead(t, h)
	c := h.client("gui")
	events := stream(t, c, []string{api.SessionScope(chiefID)}, "")
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.LeadMessageResult
	_, err := c.Call(t.Context(), "lead.message", map[string]any{"session_id": leadID, "text": "use main"}, &got)
	require.NoError(t, err)

	require.Equal(t, "chief", got.Delivered)
	require.NotEmpty(t, got.TurnID)
	until(t, events, func(ev api.Event) bool {
		return ev.Type == api.EventTurnFinished && turnID(t, ev) == got.TurnID
	})
}

func TestLeadsAreRefusedToAgents(t *testing.T) {
	h := start(t, true)
	for _, method := range []string{"lead.close", "lead.message", "lead.mark_viewed", "question.answer", "question.dismiss"} {
		t.Run(method, func(t *testing.T) {
			_, err := h.client("agent").Call(t.Context(), method, map[string]any{}, nil)

			requireReason(t, err, api.ReasonForbidden)
		})
	}
}

func TestAClosingLeadIsPublishedClosed(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventLeadChanged })

	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE leads SET closed_at = ? WHERE session_id = ?", time.Now().UnixMilli(), leadID)
	require.NoError(t, err)
	_, err = c.Call(t.Context(), "lead.mark_viewed", map[string]any{"session_id": leadID}, nil)
	require.NoError(t, err)

	until(t, events, func(ev api.Event) bool {
		var l api.Lead
		return ev.Type == api.EventLeadChanged && json.Unmarshal(ev.Data, &l) == nil && l.ClosedAt != 0
	})
}

func TestAnotherChiefsLeadIsTheWrongEndpoint(t *testing.T) {
	h := startChief(t)
	f := h.f
	other, err := f.Sessions.CreateChiefSession(f.Context, "Another chief", "/elsewhere")
	require.NoError(t, err)
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-9$$call-9", other.ID, "Theirs")
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: other.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: other.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	c := h.client("gui")

	for method, params := range map[string]map[string]any{
		"lead.message":     {"session_id": lead.ID, "text": "x"},
		"lead.close":       {"session_id": lead.ID},
		"lead.mark_viewed": {"session_id": lead.ID},
		"lead.artifacts":   {"session_id": lead.ID},
	} {
		_, err := c.Call(t.Context(), method, params, nil)
		requireReason(t, err, api.ReasonWrongEndpoint)
	}
	_, err = c.Call(t.Context(), "lead.message", map[string]any{"session_id": "nobody", "text": "x"}, nil)
	requireReason(t, err, api.ReasonNotFound)
}

func TestTheChiefWindowRefusesNewSessionsWithItsOwnReason(t *testing.T) {
	h := startChief(t)

	_, err := h.client("gui").Call(t.Context(), "session.create", map[string]any{"title": "x"}, nil)

	requireReason(t, err, api.ReasonChiefWindow)
}

func TestAnsweringAnUnknownQuestionIsNotFound(t *testing.T) {
	h := startChief(t)

	_, err := h.client("gui").Call(t.Context(), "question.answer", map[string]any{"id": 999, "text": "x"}, nil)

	requireReason(t, err, api.ReasonNotFound)
}
