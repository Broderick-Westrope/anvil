package apiserver_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

// closedLead adds a lead to the chief whose work ended a minute before
// closedAt, closed at closedAt by the close call callID.
func closedLead(t *testing.T, h *harness, title, callID string, closedAt time.Time) string {
	t.Helper()
	leadID := openLead(t, h, title)
	finishWork(t, h, leadID, closedAt.Add(-time.Minute))
	closeWith(t, h, leadID, callID, closedAt)
	return leadID
}

// finishWork ends leadID's start call, completed in at's second.
func finishWork(t *testing.T, h *harness, leadID string, at time.Time) {
	t.Helper()
	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET state = ?, finished_at = ? WHERE id = ?",
		session.SubagentCallCompleted, at.Unix(), leadID+"-start")
	require.NoError(t, err)
}

func openLead(t *testing.T, h *harness, title string) string {
	t.Helper()
	f := h.f
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-"+title+"$$call-"+title, h.chiefID, title)
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: h.chiefID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: h.chiefID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	return lead.ID
}

// closeWith closes leadID at closedAt with the close call callID, as a
// lead_close call that completed would, its end in closedAt's second.
func closeWith(t *testing.T, h *harness, leadID, callID string, closedAt time.Time) {
	t.Helper()
	f := h.f
	require.NoError(t, f.Sessions.CreateSubagentCall(f.Context, session.SubagentCall{
		ID: callID, SessionID: leadID, Kind: session.SubagentCallResume, Background: true,
		State: session.SubagentCallRunning, InstanceID: "i1",
	}))
	_, err := f.Sessions.EndLeadCloseCall(f.Context, callID, "i1", session.SubagentCallCompleted, 0,
		func(bool, []int64) string { return "closed" }, closedAt)
	require.NoError(t, err)
	_, err = f.Conn.ExecContext(f.Context, "UPDATE subagent_calls SET finished_at = ? WHERE id = ?", closedAt.Unix(), callID)
	require.NoError(t, err)
}

func listLeadIDs(t *testing.T, h *harness, params map[string]any) []string {
	t.Helper()
	var leads []api.Lead
	_, err := h.client("gui").Call(t.Context(), "lead.list", params, &leads)
	require.NoError(t, err)
	var ids []string
	for _, l := range leads {
		ids = append(ids, l.SessionID)
	}
	return ids
}

func TestLeadListClosedSinceLimitsTheClosedLeads(t *testing.T) {
	h := startChief(t)
	_, open := chiefWithLead(t, h)
	old := closedLead(t, h, "old", "msg-old$$close-old", time.UnixMilli(50_000))
	recent := closedLead(t, h, "recent", "msg-recent$$close-recent", time.UnixMilli(90_000))

	tests := map[string]struct {
		params map[string]any
		want   []string
	}{
		"open only":                    {params: map[string]any{}, want: []string{open}},
		"every closed lead":            {params: map[string]any{"include_closed": true}, want: []string{open, old, recent}},
		"closed at closed_since":       {params: map[string]any{"include_closed": true, "closed_since": 90_000}, want: []string{open, recent}},
		"closed_since alone":           {params: map[string]any{"closed_since": 50_001}, want: []string{open, recent}},
		"closed_since after every one": {params: map[string]any{"closed_since": 90_001}, want: []string{open}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tt.want, listLeadIDs(t, h, tt.params))
		})
	}
}

func TestLeadListSaysWhoClosedALead(t *testing.T) {
	h := startChief(t)
	_, open := chiefWithLead(t, h)
	closedAt := time.Now().Add(time.Hour)
	byChief := closedLead(t, h, "chief", "msg-chief$$close-chief", closedAt)
	byUser := closedLead(t, h, "user", session.UserCloseMessagePrefix+"u$$close-u", closedAt)

	var raw []map[string]any
	_, err := h.client("gui").Call(t.Context(), "lead.list", map[string]any{"include_closed": true}, &raw)
	require.NoError(t, err)

	got := map[string]map[string]any{}
	for _, l := range raw {
		got[l["session_id"].(string)] = l
	}
	require.NotContains(t, got[open], "closed_by", "absent while open")
	require.Equal(t, "chief", got[byChief]["closed_by"])
	require.Equal(t, "user", got[byUser]["closed_by"])
	require.Equal(t, true, got[byChief]["unseen"])
	require.InDelta(t, float64(closedAt.Add(-time.Minute).Unix()*1000), got[byChief]["last_activity_at"], 0, "the work's end")
	require.Equal(t, false, got[byUser]["unseen"], "the user's own close")
	require.InDelta(t, 0, got[byUser]["last_activity_at"], 0, "present when 0")
}

// leadChanged reads events until a lead.changed for leadID matches.
func leadChanged(t *testing.T, events <-chan api.Event, leadID string, match func(api.Lead) bool) api.Lead {
	t.Helper()
	var got api.Lead
	until(t, events, func(ev api.Event) bool {
		var l api.Lead
		if ev.Type != api.EventLeadChanged || json.Unmarshal(ev.Data, &l) != nil || l.SessionID != leadID {
			return false
		}
		got = l
		return match(l)
	})
	return got
}

func TestANewQuestionRepublishesItsLeadUnseen(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	_, err := c.Call(t.Context(), "lead.mark_viewed", map[string]any{"session_id": leadID}, nil)
	require.NoError(t, err)
	seen := leadChanged(t, events, leadID, func(l api.Lead) bool { return !l.Unseen })

	q, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.UnixMilli(seen.ViewedAt+1))
	require.NoError(t, err)
	apiserver.PokeQuestion(h.s, q.ID)

	got := leadChanged(t, events, leadID, func(l api.Lead) bool { return l.Unseen })
	require.Equal(t, q.CreatedAt, got.LastActivityAt)
}

func TestMarkingAClosedLeadViewedRepublishesIt(t *testing.T) {
	h := startChief(t)
	chiefWithLead(t, h)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	leadID := openLead(t, h, "chief")
	h.s.Poke()
	leadChanged(t, events, leadID, func(api.Lead) bool { return true })
	finishWork(t, h, leadID, time.Now().Add(-2*time.Minute))
	closeWith(t, h, leadID, "msg-chief$$close-chief", time.Now().Add(-time.Minute))
	h.s.Poke()
	closed := leadChanged(t, events, leadID, func(l api.Lead) bool { return l.ClosedAt != 0 })
	require.Equal(t, "chief", closed.ClosedBy)
	require.True(t, closed.Unseen)

	cursor, err := c.Call(t.Context(), "lead.mark_viewed", map[string]any{"session_id": leadID}, nil)
	require.NoError(t, err)

	got := until(t, events, func(ev api.Event) bool { return seqOf(t, ev.Seq) >= seqOf(t, cursor) })
	viewed := false
	for _, ev := range got {
		var l api.Lead
		if ev.Type == api.EventLeadChanged && json.Unmarshal(ev.Data, &l) == nil && l.SessionID == leadID {
			viewed = l.ClosedAt != 0 && l.ViewedAt != 0 && !l.Unseen && l.ClosedBy == "chief"
		}
	}
	require.True(t, viewed, "the call's cursor covers the closed lead it marked seen")
}
