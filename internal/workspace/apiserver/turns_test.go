package apiserver_test

import (
	"context"
	"encoding/json"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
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

// recordingSubmitter passes turns on to its coordinator, keeping the
// input each was sent with.
type recordingSubmitter struct {
	agent.Coordinator
	inputs chan agent.QueuedInput
}

func (r recordingSubmitter) SubmitInput(ctx context.Context, sessionID, prompt string, input agent.QueuedInput) (agent.TurnTicket, error) {
	r.inputs <- input
	return r.Coordinator.(agent.TurnSubmitter).SubmitInput(ctx, sessionID, prompt, input)
}

func TestAnAgentsTurnIsMarkedAsWrittenByAnAgent(t *testing.T) {
	tests := map[string]struct {
		agent bool
		want  agent.QueuedInput
	}{
		"a person's": {want: agent.QueuedInput{Text: "Ship tally"}},
		"an agent's": {agent: true, want: agent.QueuedInput{Text: "Ship tally", Untyped: true}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := branchfixture.New(t)
			rec := recordingSubmitter{Coordinator: f.Workspace.App().AgentCoordinator, inputs: make(chan agent.QueuedInput, 1)}
			f.Workspace.App().AgentCoordinator = rec
			h := serveFixture(t, f, func(s *apiserver.Server) { apiserver.TreatPeersAs(s, tc.agent) }, "")
			c := h.client("caller")
			sess := createSession(t, c)
			h.f.Provider.Enqueue(branchfixtureText("ok"))

			_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "Ship tally", "input": map[string]any{"text": "Ship tally"}}, nil)

			require.NoError(t, err)
			require.Equal(t, tc.want, <-rec.inputs)
		})
	}
}
