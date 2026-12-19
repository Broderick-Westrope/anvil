package workspace

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
)

type deferringCoordinator struct{ agent.Coordinator }

func (deferringCoordinator) DeferredToolCalls(sessionID string) []string {
	return []string{sessionID + "-tc1"}
}

func TestAgentDeferredToolCallsAreTheCoordinators(t *testing.T) {
	t.Parallel()

	require.Nil(t, NewAppWorkspace(&app.App{}, nil).AgentDeferredToolCalls("s"))
	ws := NewAppWorkspace(&app.App{AgentCoordinator: deferringCoordinator{}}, nil)
	require.Equal(t, []string{"s-tc1"}, ws.AgentDeferredToolCalls("s"))
}
