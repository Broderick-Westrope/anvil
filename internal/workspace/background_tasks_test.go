package workspace

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/stretchr/testify/require"
)

// backgroundCoordinator answers the background task calls with fixed values.
type backgroundCoordinator struct {
	agent.Coordinator
	listed []string
}

func (c *backgroundCoordinator) RunningBackgroundTasks(parent string) []agent.BackgroundTask {
	c.listed = append(c.listed, parent)
	return []agent.BackgroundTask{{Handle: "fixer-3a2f", ParentSessionID: parent}}
}

func (*backgroundCoordinator) BackgroundRequester(sessionID string) string {
	return "fixer-3a2f for " + sessionID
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
}

func TestBackgroundTasksWithoutACoordinator(t *testing.T) {
	t.Parallel()
	w := NewAppWorkspace(&app.App{}, nil)

	require.Nil(t, w.AgentRunningBackgroundTasks(""))
	require.Empty(t, w.AgentBackgroundRequester("child"))
}
