package apiserver_test

import (
	"encoding/json"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/stretchr/testify/require"
)

func TestTurnsStartAndFinishWithAnOutcome(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")
	h.f.Provider.Enqueue(branchfixtureText("hello"))

	var ticket api.TurnTicket
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hi"}, &ticket)
	require.NoError(t, err)

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventTurnFinished })
	var started *api.TurnStarted
	for _, ev := range got {
		if ev.Type == api.EventTurnStarted {
			var s api.TurnStarted
			require.NoError(t, json.Unmarshal(ev.Data, &s))
			started = &s
		}
	}
	require.NotNil(t, started, "turn.started precedes turn.finished")
	require.Equal(t, ticket.TurnID, started.TurnID)
	var fin api.TurnFinished
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &fin))
	require.Equal(t, api.OutcomeDone, fin.Outcome)
}

func TestACancelledTurnFinishesCancelled(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")
	started := make(chan struct{})
	h.f.Provider.Enqueue(branchfixture.Response{Text: "never", Started: started, Release: make(chan struct{})})
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hang"}, nil)
	require.NoError(t, err)
	<-started

	_, err = c.Call(t.Context(), "turn.cancel", map[string]any{"session_id": sess.ID}, nil)
	require.NoError(t, err)

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventTurnFinished })
	var fin api.TurnFinished
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &fin))
	require.Equal(t, api.OutcomeCancelled, fin.Outcome)
}

func TestBusyStateCarriesTheTurnAndItsRunningStep(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")
	started := make(chan struct{})
	release := make(chan struct{})
	h.f.Provider.Enqueue(branchfixture.Response{Text: "slow", Started: started, Release: release})
	w := attach(t, h)

	var ticket api.TurnTicket
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hi"}, &ticket)
	require.NoError(t, err)
	<-started

	var busy api.SessionBusy
	until(t, events, func(ev api.Event) bool {
		if ev.Type != api.EventSessionBusy {
			return false
		}
		require.NoError(t, json.Unmarshal(ev.Data, &busy))
		return busy.Busy && busy.RunningStepMessageID != ""
	})
	require.Equal(t, ticket.TurnID, busy.TurnID)
	require.Equal(t, sess.ID, busy.SessionID)
	go func() { _ = w.Stream(t.Context(), func(tea.Msg) {}) }()
	require.Eventually(t, func() bool { return w.AgentIsStepRunning(busy.RunningStepMessageID) }, 5e9, 1e7)

	close(release)
	until(t, events, func(ev api.Event) bool {
		var b api.SessionBusy
		return ev.Type == api.EventSessionBusy && json.Unmarshal(ev.Data, &b) == nil && !b.Busy && b.RunningStepMessageID == ""
	})
}
