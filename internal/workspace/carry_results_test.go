package workspace

import (
	"context"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/stretchr/testify/require"
)

// carryCoordinator carries every session onto a fixed leaf.
type carryCoordinator struct {
	agent.Coordinator
}

func (carryCoordinator) CarryResults(_ context.Context, sessionID string) (string, error) {
	return "carried-" + sessionID, nil
}

func TestCarryResultsReachesTheCoordinator(t *testing.T) {
	t.Parallel()
	w := NewAppWorkspace(&app.App{AgentCoordinator: carryCoordinator{}}, nil)

	leaf, err := w.AgentCarryResults(t.Context(), "s")
	require.NoError(t, err)
	require.Equal(t, "carried-s", leaf)
}

func TestCarryResultsWithoutACoordinatorCarriesNothing(t *testing.T) {
	t.Parallel()
	w := NewAppWorkspace(&app.App{}, nil)

	leaf, err := w.AgentCarryResults(t.Context(), "s")
	require.NoError(t, err, "there is nothing to carry, so navigation doesn't warn")
	require.Empty(t, leaf)
}
