package apiserver

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/journal"
	"github.com/stretchr/testify/require"
)

func newTestTurns() *turns {
	return newTurns(&Server{rec: newRecorder(journal.New(1 << 20))})
}

func TestASessionStaysBusyWhileItHasATurnOrARunningStep(t *testing.T) {
	t.Parallel()
	tr := newTestTurns()

	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "t1", Started: true})
	require.Equal(t, []api.SessionBusy{{SessionID: "s", TurnID: "t1"}}, tr.busyStates(), "a started turn is kept before the run reports busy")

	tr.step("s", "m1", true)
	tr.observe(agent.TurnEvent{SessionID: "s", TurnID: "t1"})
	require.Equal(t, []api.SessionBusy{{SessionID: "s", RunningStepMessageID: "m1"}}, tr.busyStates(), "a running step outlives its turn")

	tr.step("s", "m1", false)
	require.Empty(t, tr.busyStates())
}
