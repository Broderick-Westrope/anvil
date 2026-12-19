package workspace

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
)

type drainCoordinator struct {
	agent.Coordinator
	mu        sync.Mutex
	deadline  time.Duration
	resumed   bool
	resumeErr error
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
	return c.resumeErr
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

func TestAnAbandonedReloadThatCantResumeLogsWhy(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	coord := &drainCoordinator{resumeErr: errors.New("database is locked")}
	ws := NewAppWorkspace(&app.App{AgentCoordinator: coord}, nil)
	resume, err := ws.AgentDrain(t.Context())
	require.NoError(t, err)

	resume()

	require.Contains(t, logs.String(), "Failed to resume after an abandoned reload")
	require.Contains(t, logs.String(), "database is locked")
}
