package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// hangingSession connects to an in-memory server whose tool "wait"
// answers after 2 seconds, longer than the tests' 1-second limit, like a
// server whose connection died while the laptop slept. It does answer
// eventually, so closing the session in cleanup doesn't wait forever.
func hangingSession(t *testing.T) *ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server := mcp.NewServer(&mcp.Implementation{Name: "hangs"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "wait"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
		return &mcp.CallToolResult{}, nil, nil
	})
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	clientSession, err := mcp.NewClient(&mcp.Implementation{Name: "anvil-test"}, nil).Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	return &ClientSession{ClientSession: clientSession, cancel: cancel}
}

// runAgainst runs tool on a hanging server configured as server, under
// name, and returns the error.
func runAgainst(t *testing.T, name, tool string, server config.MCPConfig) error {
	t.Helper()
	sessions.Set(name, hangingSession(t))
	t.Cleanup(func() {
		if s, ok := sessions.Take(name); ok {
			_ = s.Close()
		}
		states.Del(name)
	})
	cfg := config.NewTestStore(&config.Config{MCP: config.MCPs{name: server}})
	_, err := RunTool(context.Background(), cfg, name, tool, "{}")
	return err
}

func TestRunToolGivesUpOnACallThatNeverAnswers(t *testing.T) {
	err := runAgainst(t, "test-hangs", "wait", config.MCPConfig{Type: config.MCPHttp, ToolTimeout: 1})

	require.ErrorContains(t, err, "didn't answer within 1s")
	require.ErrorContains(t, err, "may have run", "a retry could repeat a call that did its work")
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestRunToolLetsALocalServerTakeItsTime(t *testing.T) {
	err := runAgainst(t, "test-slow-stdio", "wait", config.MCPConfig{Type: config.MCPStdio, ToolTimeout: 1})

	require.NoError(t, err, "a local server's process ends its calls if it dies, and its long calls are often real work")
}

func TestRunToolHonoursAServersOwnToolTimeout(t *testing.T) {
	err := runAgainst(t, "test-slow-remote", "wait", config.MCPConfig{Type: config.MCPSSE, ToolTimeout: 30})

	require.NoError(t, err, "a server set to allow longer calls gets them")
}

func TestRunToolPassesAnOrdinaryErrorThrough(t *testing.T) {
	err := runAgainst(t, "test-unknown-tool", "missing", config.MCPConfig{Type: config.MCPHttp, ToolTimeout: 1})

	require.Error(t, err)
	require.NotContains(t, err.Error(), "didn't answer", "only a call that ran out of time is reported as one")
}

func TestTheDefaultToolTimeoutIsTenMinutes(t *testing.T) {
	t.Parallel()
	require.Equal(t, 10*time.Minute, toolCallTimeout)
}

func TestRunToolUsesTheDefaultWhenAServerSetsNoLimit(t *testing.T) {
	err := runAgainst(t, "test-default-limit", "wait", config.MCPConfig{Type: config.MCPHttp})

	require.NoError(t, err, "no tool_timeout means the 10-minute default, not none at all")
}
