package workspace

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
)

type refusingCoordinator struct {
	agent.Coordinator
	err error
}

func (c refusingCoordinator) RunInput(context.Context, string, string, agent.QueuedInput) (*fantasy.AgentResult, error) {
	return nil, c.err
}

func TestAgentRunTellsARefusedPromptFromAStoppedTurn(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		err     error
		refused bool
	}{
		"refused before admission": {err: fmt.Errorf("submit: %w", agent.ErrRefusedForRestart), refused: true},
		"stopped by the drain":     {err: fmt.Errorf("run: %w", agent.ErrRestarting)},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := NewAppWorkspace(&app.App{AgentCoordinator: refusingCoordinator{err: tc.err}}, nil)

			err := ws.AgentRun(t.Context(), "s", "hi", agent.QueuedInput{Text: "hi"})

			require.Equal(t, tc.refused, errors.Is(err, ErrRestartRefused))
		})
	}
}
