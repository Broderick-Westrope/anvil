package apiserver_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestAChangedQuestionIsPublishedPastOneThatCantBeRead(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	q, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Now())
	require.NoError(t, err)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })

	apiserver.PokeQuestion(h.s, -1)
	apiserver.PokeQuestion(h.s, q.ID)

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventLeadQuestionChanged })
	ev := got[len(got)-1]
	require.Equal(t, fmt.Sprintf("question:%d", q.ID), ev.Key)
	var wire api.Question
	require.NoError(t, json.Unmarshal(ev.Data, &wire))
	require.Equal(t, "Which branch?", wire.Body)
}

func TestALeadThatVanishesIsPublishedClosed(t *testing.T) {
	h := startChief(t)
	chiefID, leadID := chiefWithLead(t, h)
	kept, err := h.f.Sessions.CreateTaskSession(h.f.Context, "msg-2$$call-2", chiefID, "Keep going")
	require.NoError(t, err)
	_, err = h.f.Sessions.CreateLeadSubagent(h.f.Context, session.Subagent{
		SessionID: kept.ID, ParentSessionID: chiefID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chiefID}, session.SubagentCall{ID: kept.ID + "-start", SessionID: kept.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	h.s.Poke()
	seen := map[string]bool{}
	until(t, events, func(ev api.Event) bool {
		var l api.Lead
		if ev.Type == api.EventLeadChanged && json.Unmarshal(ev.Data, &l) == nil {
			seen[l.SessionID] = true
		}
		return seen[leadID] && seen[kept.ID]
	})

	_, err = h.f.Conn.ExecContext(h.f.Context, "DELETE FROM leads WHERE session_id = ?", leadID)
	require.NoError(t, err)
	h.s.Poke()

	until(t, events, func(ev api.Event) bool {
		var l api.Lead
		return ev.Type == api.EventLeadChanged && json.Unmarshal(ev.Data, &l) == nil && l.SessionID == leadID && l.DisplayState == "closed"
	})
}

func TestAJobsLastOutputIsPublishedToTheTenSeconds(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("tui"))
	bs, err := shell.GetBackgroundShellManager().Start(h.f.Context, t.TempDir(), nil, "echo hi; sleep 30", "a talker")
	require.NoError(t, err)
	t.Cleanup(func() { _ = shell.GetBackgroundShellManager().Kill(bs.ID()) })
	id, err := shell.GetBackgroundShellManager().Publish(h.f.Context, bs.ID(), shell.PublishOptions{SessionID: sess.ID})
	require.NoError(t, err)

	var job api.Job
	require.Eventually(t, func() bool {
		h.s.Poke()
		for _, j := range snapshotOf(t, h, api.ScopeProject).Jobs {
			if j.ID == id && !j.LastOutputAt.IsZero() {
				job = j
				return true
			}
		}
		return false
	}, 10*time.Second, 100*time.Millisecond)

	require.Equal(t, job.LastOutputAt.Truncate(10*time.Second), job.LastOutputAt, "output times are coarse so a chatty job doesn't flood the journal")
}
