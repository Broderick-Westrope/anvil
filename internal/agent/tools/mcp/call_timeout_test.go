package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// hangingSession connects to an in-memory server whose only tool answers
// after far longer than the test's call timeout, like a server whose
// connection died while the laptop slept. It does answer eventually, so
// closing the session in cleanup doesn't wait forever on the handler.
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

func TestRunToolGivesUpOnACallThatNeverAnswers(t *testing.T) {
	const name = "test-hangs"
	sessions.Set(name, hangingSession(t))
	t.Cleanup(func() {
		if s, ok := sessions.Take(name); ok {
			_ = s.Close()
		}
		states.Del(name)
	})
	orig := toolCallTimeout
	toolCallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { toolCallTimeout = orig })
	cfg := config.NewTestStore(&config.Config{MCP: config.MCPs{name: {Type: config.MCPHttp}}})

	done := make(chan error, 1)
	go func() {
		_, err := RunTool(context.Background(), cfg, name, "wait", "{}")
		done <- err
	}()

	select {
	case err := <-done:
		require.ErrorContains(t, err, "didn't answer within 50ms")
		require.ErrorContains(t, err, "may have run", "a retry could repeat a call that did its work")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(10 * time.Second):
		t.Fatal("a call that never answers must not hang the turn")
	}
}

func TestRunToolLetsALocalServerTakeItsTime(t *testing.T) {
	const name = "test-slow-stdio"
	sessions.Set(name, hangingSession(t))
	t.Cleanup(func() {
		if s, ok := sessions.Take(name); ok {
			_ = s.Close()
		}
		states.Del(name)
	})
	orig := toolCallTimeout
	toolCallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { toolCallTimeout = orig })
	cfg := config.NewTestStore(&config.Config{MCP: config.MCPs{name: {Type: config.MCPStdio}}})

	_, err := RunTool(context.Background(), cfg, name, "wait", "{}")

	require.NoError(t, err, "a local server's process ends its calls if it dies, and its long calls are often real work")
}

func TestRunToolHonoursAServersOwnToolTimeout(t *testing.T) {
	const name = "test-slow-remote"
	sessions.Set(name, hangingSession(t))
	t.Cleanup(func() {
		if s, ok := sessions.Take(name); ok {
			_ = s.Close()
		}
		states.Del(name)
	})
	orig := toolCallTimeout
	toolCallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { toolCallTimeout = orig })
	cfg := config.NewTestStore(&config.Config{MCP: config.MCPs{name: {Type: config.MCPHttp, ToolTimeout: 30}}})

	_, err := RunTool(context.Background(), cfg, name, "wait", "{}")

	require.NoError(t, err, "a server set to allow longer calls gets them")
}
