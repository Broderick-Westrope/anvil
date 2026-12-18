package remote_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

const (
	shortDeadline = 50 * time.Millisecond
	slowAnswer    = 6 * shortDeadline
)

// A call that waits on a model or connects an MCP server legitimately runs
// past a write's deadline, so it gets a longer one of its own.
func TestLongCallsOutlastAWritesDeadline(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		method string
		run    func(w *remote.Workspace, name string) error
	}{
		"compact": {method: "session.compact", run: func(w *remote.Workspace, _ string) error {
			return w.AgentSummarize(context.Background(), "s")
		}},
		"regenerate a title": {method: "session.regenerate_title", run: func(w *remote.Workspace, _ string) error {
			return w.AgentRegenerateTitle(context.Background(), "s")
		}},
		"enable an MCP server": {method: "mcp.set_enabled", run: func(w *remote.Workspace, name string) error {
			return w.EnableMCP(context.Background(), name)
		}},
		"enable docker MCP": {method: "mcp.docker_set", run: func(w *remote.Workspace, _ string) error {
			return w.EnableDockerMCP(context.Background())
		}},
		"refresh an MCP server's tools": {method: "mcp.refresh", run: func(w *remote.Workspace, name string) error {
			w.RefreshMCPTools(context.Background(), name)
			if got := warnings("name", name); len(got) > 0 {
				return errors.New(got[0])
			}
			return nil
		}},
		"fetch an MCP prompt": {method: "mcp.prompt_get", run: func(w *remote.Workspace, name string) error {
			_, err := w.GetMCPPrompt(name, "p", nil)
			return err
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.result(tc.method, map[string]any{})
			f.delay(tc.method, slowAnswer)
			w := attach(t, f)
			remote.ShortenDeadlines(w, shortDeadline)

			require.NoError(t, tc.run(w, unique(t)))
		})
	}
}

func TestAWriteGivesUpAtItsDeadline(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		method string
		run    func(w *remote.Workspace) error
	}{
		"rename a session": {method: "session.rename", run: func(w *remote.Workspace) error {
			return w.RenameSession(context.Background(), "s", "title", true)
		}},
		"disable an MCP server": {method: "mcp.set_enabled", run: func(w *remote.Workspace) error {
			return w.DisableMCP("gh")
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.result(tc.method, map[string]any{})
			f.delay(tc.method, slowAnswer)
			w := attach(t, f)
			remote.ShortenDeadlines(w, shortDeadline)

			require.ErrorIs(t, tc.run(w), context.DeadlineExceeded)
		})
	}
}

// The MCP prompt margin sits on top of the server's own 30s bound, and the
// MCP connect deadline covers two attempts at a 30s OAuth connect timeout
// with their auth probes and listing.
func TestDefaultDeadlines(t *testing.T) {
	t.Parallel()

	require.Equal(t, map[string]time.Duration{
		"read":          5 * time.Second,
		"write":         30 * time.Second,
		"agent":         10 * time.Minute,
		"mcp connect":   5 * time.Minute,
		"prompt margin": 5 * time.Second,
	}, remote.DefaultDeadlines())
}
