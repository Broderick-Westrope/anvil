package workspace

import (
	"context"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/stretchr/testify/require"
)

// backgroundCoordinator answers the background task calls with fixed values.
type backgroundCoordinator struct {
	agent.Coordinator
	listed      []string
	interrupted int
	reopened    int
}

func (c *backgroundCoordinator) RunningBackgroundTasks(parent string) []agent.BackgroundTask {
	c.listed = append(c.listed, parent)
	return []agent.BackgroundTask{{Handle: "fixer-3a2f", ParentSessionID: parent}}
}

func (*backgroundCoordinator) BackgroundRequester(sessionID string) string {
	return "fixer-3a2f for " + sessionID
}

func (c *backgroundCoordinator) InterruptBackgroundTasks(context.Context) func() {
	c.interrupted++
	return func() { c.reopened++ }
}

func TestBackgroundTasksReachTheCoordinator(t *testing.T) {
	t.Parallel()
	coord := &backgroundCoordinator{}
	w := NewAppWorkspace(&app.App{AgentCoordinator: coord}, nil)

	require.Equal(t,
		[]agent.BackgroundTask{{Handle: "fixer-3a2f", ParentSessionID: "parent"}},
		w.AgentRunningBackgroundTasks("parent"))
	require.Equal(t, []string{"parent"}, coord.listed)
	require.Equal(t, "fixer-3a2f for child", w.AgentBackgroundRequester("child"))

	reopen := w.AgentInterruptBackgroundTasks(t.Context())
	require.Equal(t, 1, coord.interrupted)
	reopen()
	require.Equal(t, 1, coord.reopened)
}

func TestBackgroundTasksWithoutACoordinator(t *testing.T) {
	t.Parallel()
	w := NewAppWorkspace(&app.App{}, nil)

	require.Nil(t, w.AgentRunningBackgroundTasks(""))
	require.Empty(t, w.AgentBackgroundRequester("child"))
	reopen := w.AgentInterruptBackgroundTasks(t.Context())
	require.NotNil(t, reopen)
	reopen()
}
