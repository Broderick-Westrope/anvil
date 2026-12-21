package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

func newChiefBashToolForTest(t *testing.T, timeout time.Duration) fantasy.AgentTool {
	t.Helper()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	dir := t.TempDir()
	return newChiefBashTool(permissions, dir, dir, nil, timeout)
}

func chiefBashContext() context.Context {
	return context.WithValue(context.Background(), SessionIDContextKey, "chief-session")
}

func TestChiefBashTool_ReturnsAQuickCommandsOutput(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, ChiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "echo done"})

	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "done")
	var meta BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.False(t, meta.Background)
	require.Empty(t, meta.ShellID)
}

func TestChiefBashTool_StopsACommandAtTheTimeoutRatherThanBackgroundingIt(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, 300*time.Millisecond)

	started := time.Now()
	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "echo before; sleep 5; echo late"})

	require.Less(t, time.Since(started), 4*time.Second, "the command is stopped, not waited out")
	require.Contains(t, resp.Content, "before")
	require.NotContains(t, resp.Content, "late")
	require.Contains(t, resp.Content, "stopped after 300ms")
	require.NotContains(t, resp.Content, "aborted before completion", "one line says it stopped")
	require.Contains(t, resp.Content, "lead")
	var meta BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.False(t, meta.Background)
	require.Empty(t, meta.ShellID)
	require.True(t, meta.Interrupted)
}

func TestChiefBashTool_ACancelledCallStopsItsCommand(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, ChiefCommandTimeout)
	ctx, cancel := context.WithTimeout(chiefBashContext(), 200*time.Millisecond)
	defer cancel()
	input, err := json.Marshal(BashParams{Command: "sleep 5"})
	require.NoError(t, err)

	started := time.Now()
	_, err = tool.Run(ctx, fantasy.ToolCall{ID: "cancelled", Name: BashToolName, Input: string(input)})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(started), 4*time.Second)
}

func TestChiefOutputCapKeepsOutputAtTheLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	atLimit := strings.Repeat("a", ChiefMaxOutputLength)

	require.Equal(t, atLimit, truncateOutput(atLimit, dir, ChiefMaxOutputLength))
	require.Contains(t, truncateOutput(atLimit+"a", dir, ChiefMaxOutputLength), "lines truncated")
}

func TestChiefBashTool_IgnoresBackgroundRequests(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, ChiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "echo now", RunInBackground: true, AutoBackgroundAfter: 1})

	require.Contains(t, resp.Content, "now")
	var meta BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.False(t, meta.Background)
}

func TestChiefBashTool_CapsOutputAtTheChiefLimit(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, ChiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "seq 1 20000; seq 1 20000 >&2"})

	require.Contains(t, resp.Content, "lines truncated, full output: ")
	head, _, _ := strings.Cut(resp.Content, "\n\n...")
	require.LessOrEqual(t, len(strings.ReplaceAll(head, "\n", "")), ChiefMaxOutputLength/2)
	require.Less(t, len(strings.ReplaceAll(resp.Content, "\n", "")), ChiefMaxOutputLength+1000)
}

func TestChiefBashTool_StillBlocksBannedCommands(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, ChiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "curl https://example.com"})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "command blocked")
}

func TestChiefBashTool_SchemaOffersNoBackgroundOptions(t *testing.T) {
	t.Parallel()
	info := newChiefBashToolForTest(t, ChiefCommandTimeout).Info()

	require.Equal(t, BashToolName, info.Name)
	require.True(t, info.Parallel, "several checks in one step share one timeout")
	require.Contains(t, info.Parameters, "command")
	require.Contains(t, info.Parameters, "working_dir")
	require.NotContains(t, info.Parameters, "run_in_background")
	require.NotContains(t, info.Parameters, "auto_background_after")
	require.Contains(t, info.Description, "30 seconds")
	require.NotContains(t, info.Description, "run_in_background")
}

func TestChiefLimits(t *testing.T) {
	t.Parallel()
	require.Equal(t, 30*time.Second, ChiefCommandTimeout)
	require.Equal(t, 8000, ChiefMaxOutputLength)
}

// Not parallel: a restart's drain holds the process-wide shell manager.
func TestChiefBashTool_StopsACommandAtTheTimeoutEvenInARestartDrain(t *testing.T) {
	bgManager := shell.GetBackgroundShellManager()
	bgManager.KillForRestart(t.Context())
	t.Cleanup(bgManager.EndRestart)
	tool := newChiefBashToolForTest(t, 300*time.Millisecond)

	started := time.Now()
	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "sleep 5"})

	require.Less(t, time.Since(started), 4*time.Second, "the drain doesn't hold the chief past its timeout")
	require.Contains(t, resp.Content, "stopped after 300ms")
}
