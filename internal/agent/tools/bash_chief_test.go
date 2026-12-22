package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

func newChiefBashToolIn(t *testing.T, dir, spillDir string, timeout time.Duration) fantasy.AgentTool {
	t.Helper()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	return newChiefBashTool(permissions, dir, spillDir, nil, timeout)
}

// requireNeverRuns fails if the file a stopped command would have made by
// now appears, so a stop that leaves the command running is caught.
func requireNeverRuns(t *testing.T, path string) {
	t.Helper()
	require.Never(t, func() bool {
		_, err := os.Stat(path)
		return err == nil
	}, 1500*time.Millisecond, 50*time.Millisecond)
}

func chiefBashContext() context.Context {
	return context.WithValue(context.Background(), SessionIDContextKey, "chief-session")
}

func chiefMeta(t *testing.T, resp fantasy.ToolResponse) BashResponseMetadata {
	t.Helper()
	var meta BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	return meta
}

func TestChiefBashTool_ReturnsAQuickCommandsOutput(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, chiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "echo done"})

	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "done")
	meta := chiefMeta(t, resp)
	require.False(t, meta.Background)
	require.Empty(t, meta.ShellID)
}

func TestChiefBashTool_StopsACommandAtTheTimeoutRatherThanBackgroundingIt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tool := newChiefBashToolIn(t, dir, dir, 300*time.Millisecond)

	started := time.Now()
	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "echo before; sleep 1; echo late; touch late.txt"})
	requireNeverRuns(t, filepath.Join(dir, "late.txt"))

	require.Less(t, time.Since(started), 4*time.Second, "the command is stopped, not waited out")
	require.Contains(t, resp.Content, "before")
	require.NotContains(t, resp.Content, "late")
	require.Contains(t, resp.Content, "Command stopped after 300ms: the chief's shell is for quick checks, so hand anything slower to a lead.")
	require.NotContains(t, resp.Content, "aborted before completion", "one line says it stopped")
	require.True(t, resp.IsError, "a stopped command isn't a success")
	meta := chiefMeta(t, resp)
	require.False(t, meta.Background)
	require.Empty(t, meta.ShellID)
	require.True(t, meta.Interrupted)
}

func TestChiefStopNote(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		killErr error
		want    string
	}{
		"stopped":          {want: "\nCommand stopped after 30s: the chief's shell is for quick checks, so hand anything slower to a lead."},
		"could not stop":   {killErr: shell.ErrKillTimeout, want: "\nCommand ran past 30s and could not be stopped, so it may still be running. Hand anything slower to a lead."},
		"other kill error": {killErr: errors.New("not found"), want: "\nCommand stopped after 30s: the chief's shell is for quick checks, so hand anything slower to a lead."},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, newChiefLaunch(chiefCommandTimeout).stopNote(tc.killErr))
		})
	}
}

func TestChiefBashTool_ACancelledCallStopsItsCommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tool := newChiefBashToolIn(t, dir, dir, chiefCommandTimeout)
	ctx, cancel := context.WithTimeout(chiefBashContext(), 200*time.Millisecond)
	defer cancel()
	input, err := json.Marshal(BashParams{Command: "sleep 1; touch late.txt"})
	require.NoError(t, err)

	started := time.Now()
	_, err = tool.Run(ctx, fantasy.ToolCall{ID: "cancelled", Name: BashToolName, Input: string(input)})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(started), 4*time.Second)
	requireNeverRuns(t, filepath.Join(dir, "late.txt"))
}

func TestChiefBashTool_RefusesCommandsThatBackgroundThemselves(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"trailing ampersand":     "sleep 37 & echo started",
		"background in a group":  "{ sleep 37 & }; echo started",
		"background in subshell": "(sleep 37 &)",
	}
	for name, command := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool := newChiefBashToolForTest(t, chiefCommandTimeout)

			resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: command})

			require.True(t, resp.IsError)
			require.Contains(t, resp.Content, "the chief's shell has no background mode")
		})
	}
}

func TestChiefBashTool_RunsCommandsThatDontBackground(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		command string
		want    string
	}{
		"chain and pipe":     {command: "echo a && echo b 2>&1 | cat", want: "a\nb"},
		"quoted ampersand":   {command: `echo "a & b"`, want: "a & b"},
		"unparsable command": {command: `echo "unterminated`, want: "could not parse"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool := newChiefBashToolForTest(t, chiefCommandTimeout)

			resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: tc.command})

			require.NotContains(t, resp.Content, "no background mode")
			require.Contains(t, resp.Content, tc.want)
		})
	}
}

func TestChiefBashTool_AsksPermissionAsBashDoes(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		command      string
		wantRequests int
		wantDenied   bool
	}{
		"a command bash asks about is denied": {command: "touch made.txt", wantRequests: 1, wantDenied: true},
		"a safe read asks nothing":            {command: "pwd", wantRequests: 0},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			perms := &recordingPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
			tool := newChiefBashTool(perms, dir, dir, nil, chiefCommandTimeout)

			resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: tc.command})

			require.Equal(t, tc.wantRequests, perms.requestCount)
			require.Equal(t, tc.wantDenied, strings.Contains(resp.Content, "Permission denied"), resp.Content)
			if tc.wantDenied {
				require.NoFileExists(t, dir+"/made.txt")
			}
		})
	}
}

func TestChiefBashTool_IgnoresBackgroundRequests(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, chiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "echo now", RunInBackground: true, AutoBackgroundAfter: 1})

	require.Contains(t, resp.Content, "now")
	require.False(t, chiefMeta(t, resp).Background)
}

func TestChiefBashTool_CapsOutputAcrossStreams(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, chiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "seq 1 20000; seq 1 20000 >&2"})

	head, rest, ok := strings.Cut(resp.Content, "\n\n... [")
	require.True(t, ok)
	require.Len(t, []rune(head), chiefMaxOutputLength/2)
	require.True(t, strings.HasPrefix(head, "1\n2\n"))
	require.True(t, strings.Contains(resp.Content, "\n19999\n20000\n"), "the tail is kept")
	require.Less(t, len([]rune(resp.Content)), chiefMaxOutputLength+400)
	_, rest, ok = strings.Cut(rest, "full output: ")
	require.True(t, ok)
	path, _, ok := strings.Cut(rest, "] ...")
	require.True(t, ok)
	spilled, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(spilled), "\n10000\n", "the spill holds the middle, not a capped copy")
	require.Equal(t, 2, strings.Count(string(spilled), "\n19999\n"), "both streams in full")
}

func TestChiefBashTool_StripsANSIStyling(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, chiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: `printf '\033[31mred\033[0m'`})

	require.True(t, strings.HasPrefix(resp.Content, "red\n"), resp.Content)
}

func TestChiefBashTool_SaysWhenTheFullOutputCouldNotBeSaved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	tool := newChiefBashToolIn(t, dir, filepath.Join(blocker, "spill"), chiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "printf '%09000d' 0"})

	require.Contains(t, resp.Content, "\n... [1000 characters truncated; the full output could not be saved] ...\n")
}

func TestChiefBashTool_CountsCharactersNotBytes(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		count     int
		truncated bool
	}{
		"at the cap":  {count: chiefMaxOutputLength},
		"one past it": {count: chiefMaxOutputLength + 1, truncated: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool := newChiefBashToolForTest(t, chiefCommandTimeout)

			resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "printf '%s' '" + strings.Repeat("界", tc.count) + "'"})

			require.Equal(t, tc.truncated, strings.Contains(resp.Content, "characters truncated"))
		})
	}
}

func TestChiefBashTool_CountsNewlinesTowardTheCap(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, chiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "yes '' | head -n 20000"})

	require.Contains(t, resp.Content, "[12000 characters truncated, full output: ")
	require.Less(t, strings.Count(resp.Content, "\n"), chiefMaxOutputLength+10)
}

func TestChiefBashTool_KeepsOutputAtTheCap(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		width     string
		truncated bool
	}{
		"at the cap":  {width: "8000"},
		"one past it": {width: "8001", truncated: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool := newChiefBashToolForTest(t, chiefCommandTimeout)

			resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "printf '%0" + tc.width + "d' 0"})

			require.Equal(t, tc.truncated, strings.Contains(resp.Content, "characters truncated"))
		})
	}
}

func TestChiefBashTool_StillBlocksBannedCommands(t *testing.T) {
	t.Parallel()
	tool := newChiefBashToolForTest(t, chiefCommandTimeout)

	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "curl https://example.com"})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "command blocked")
}

func TestChiefBashTool_SchemaOffersNoBackgroundOptions(t *testing.T) {
	t.Parallel()
	info := newChiefBashToolForTest(t, chiefCommandTimeout).Info()

	require.Equal(t, BashToolName, info.Name)
	require.True(t, info.Parallel, "several checks in one step share one timeout")
	require.Contains(t, info.Parameters, "command")
	require.Contains(t, info.Parameters, "working_dir")
	require.NotContains(t, info.Parameters, "run_in_background")
	require.NotContains(t, info.Parameters, "auto_background_after")
	require.Contains(t, info.Description, "stop after 30 seconds")
	require.Contains(t, info.Description, "about 8000 characters")
	require.Contains(t, info.Description, "Commands that change anything (a shell edit, push, merge or checkout) go to a lead, and comments and posts are his to send; the one exception is staging and committing the topic docs you edited.")
	require.NotContains(t, info.Description, "run_in_background")
}

func TestChiefBashTool_Limits(t *testing.T) {
	t.Parallel()
	require.Equal(t, 30*time.Second, chiefCommandTimeout)
	require.Equal(t, 8000, chiefMaxOutputLength)
}

// Not parallel: a restart's drain holds the process-wide shell manager.
func TestChiefBashTool_StopsACommandAtTheTimeoutEvenInARestartDrain(t *testing.T) {
	bgManager := shell.GetBackgroundShellManager()
	bgManager.KillForRestart(t.Context())
	t.Cleanup(bgManager.EndRestart)
	dir := t.TempDir()
	tool := newChiefBashToolIn(t, dir, dir, 300*time.Millisecond)

	started := time.Now()
	resp := runBashTool(t, chiefBashContext(), tool, BashParams{Command: "sleep 1; touch late.txt"})

	require.Less(t, time.Since(started), 4*time.Second, "the drain doesn't hold the chief past its timeout")
	require.Contains(t, resp.Content, "stopped after 300ms")
	requireNeverRuns(t, filepath.Join(dir, "late.txt"))
}
