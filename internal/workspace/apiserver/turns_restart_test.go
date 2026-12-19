package apiserver

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
)

func TestARestartedTurnFinishesRestartingAndItsResumeNamesIt(t *testing.T) {
	t.Parallel()
	tr := newTestTurns()

	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e1.t4", Started: true})
	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e1.t4", Err: fmt.Errorf("run: %w", agent.ErrRestarting)})
	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e2.t1", Started: true, Resumes: "e1.t4"})

	require.Equal(t, []api.SessionBusy{{SessionID: "s", TurnID: "e2.t1", Resumes: "e1.t4"}}, tr.busyStates())
	entries, _ := tr.s.rec.j.Since(0, 100)
	var finished api.TurnFinished
	var started []api.TurnStarted
	for _, e := range entries {
		switch e.Type {
		case api.EventTurnFinished:
			require.NoError(t, json.Unmarshal(e.Data, &finished))
		case api.EventTurnStarted:
			var s api.TurnStarted
			require.NoError(t, json.Unmarshal(e.Data, &s))
			started = append(started, s)
		}
	}
	require.Equal(t, api.OutcomeRestarting, finished.Outcome)
	require.Empty(t, finished.Error, "a restart isn't an error")
	require.Len(t, started, 2)
	require.Equal(t, "e1.t4", started[1].Resumes)
}

func TestBusyListsATurnsDeferredCallsUntilItsResumeStarts(t *testing.T) {
	t.Parallel()
	tr := newTestTurns()

	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e1.t4", Started: true})
	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e1.t4", Err: agent.ErrRestarting, DeferredToolCallIDs: []string{"tc1", "tc2"}})
	require.Equal(t, []api.SessionBusy{{SessionID: "s", DeferredToolCallIDs: []string{"tc1", "tc2"}}}, tr.busyStates())

	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e2.t1", Started: true, Resumes: "e1.t4"})
	require.Equal(t, []api.SessionBusy{{SessionID: "s", TurnID: "e2.t1", Resumes: "e1.t4"}}, tr.busyStates())
}

func TestAQueuedItemDroppedAfterARestartKeepsTheDeferredCalls(t *testing.T) {
	t.Parallel()
	tr := newTestTurns()
	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e1.t4", Started: true})
	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e1.t4", Err: agent.ErrRestarting, DeferredToolCallIDs: []string{"tc1"}})

	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "e1.t5", Dropped: true, Reason: "cancelled"})

	require.Equal(t, []api.SessionBusy{{SessionID: "s", DeferredToolCallIDs: []string{"tc1"}}}, tr.busyStates())
}
