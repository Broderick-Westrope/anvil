package workspace

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
)

// drainCoordinator records a restart's drain and resume.
type drainCoordinator struct {
	agent.Coordinator
	mu       sync.Mutex
	deadline time.Duration
	resumed  bool
}

func (c *drainCoordinator) Drain(_ context.Context, deadline time.Duration, _ agent.DrainOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = deadline
	return nil
}

func (c *drainCoordinator) ResumeAfterRestart(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resumed = true
	return nil
}

func TestAgentDrainDrainsForARestartAndResumesInPlace(t *testing.T) {
	t.Parallel()
	coord := &drainCoordinator{}
	ws := NewAppWorkspace(&app.App{AgentCoordinator: coord}, nil)

	resume, err := ws.AgentDrain(t.Context())

	require.NoError(t, err)
	require.Equal(t, agent.DefaultDrainDeadline, coord.deadline)
	require.False(t, coord.resumed)
	resume()
	require.True(t, coord.resumed, "a reload that gives up after the drain resumes its turns in place")
}
