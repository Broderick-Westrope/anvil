package cmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// TestOutputSessionHumanPrintsTheTranscript swaps os.Stdout, so it must
// not run in parallel.
func TestOutputSessionHumanPrintsTheTranscript(t *testing.T) {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	prev := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = prev })

	sess := session.Session{ID: "11111111-2222-3333-4444-555555555555", Title: "Show me"}
	msgs := []*message.Message{
		{ID: "u1", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "first question"}}},
		{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{
			message.TextContent{Text: "first answer"},
			message.Finish{Reason: message.FinishReasonEndTurn},
		}},
	}

	require.NoError(t, outputSessionHuman(t.Context(), nil, sess, msgs, nil))
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)

	text := ansi.Strip(string(out))
	require.Contains(t, text, "Title: Show me")
	require.Contains(t, text, "UUID:  "+sess.ID)
	require.Contains(t, text, "first question")
	require.Contains(t, text, "first answer")
}

// TestOutputSessionHumanShowsADeferredCallWaitingForTheRestart swaps
// os.Stdout, so it must not run in parallel.
func TestOutputSessionHumanShowsADeferredCallWaitingForTheRestart(t *testing.T) {
	sess := session.Session{ID: "11111111-2222-3333-4444-555555555555", Title: "Show me"}
	msgs := []*message.Message{
		{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{
			message.ToolCall{ID: "tc1", Name: "bash", Input: `{"command":"make"}`, Finished: true},
			message.ToolCall{ID: "tc2", Name: "bash", Input: `{"command":"make test"}`, Finished: true},
			message.Finish{Reason: message.FinishReasonToolUse},
		}},
	}

	out := stdoutOf(t, func() error { return outputSessionHuman(t.Context(), nil, sess, msgs, []string{"tc1"}) })

	require.Contains(t, out, "Bash make · waiting for restart")
	require.Equal(t, 1, strings.Count(out, "waiting for restart"), "only the deferred call waits for the restart")
}

// sessionWithADeferredCall stores a session in dir whose bash call tc1 a
// resume marker deferred, and returns it.
func sessionWithADeferredCall(t *testing.T, dir string) session.Session {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	conn, err := db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	q := db.New(conn)
	sess, err := session.NewService(q, conn).Create(t.Context(), "Show me", dir)
	require.NoError(t, err)
	_, err = message.NewService(q, message.WithConn(conn)).Create(t.Context(), sess.ID, message.CreateMessageParams{
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.ToolCall{ID: "tc1", Name: "bash", Input: `{"command":"make"}`, Finished: true},
			message.Finish{Reason: message.FinishReasonToolUse},
		},
	})
	require.NoError(t, err)
	require.NoError(t, restart.NewStore(q).SaveMarker(t.Context(), restart.Marker{
		Owner: jobstore.Runner{InstanceID: "inst"}, SessionID: sess.ID, DeferredCalls: []restart.DeferredCall{{ToolCallID: "tc1", ToolName: "bash"}},
	}))
	require.NoError(t, db.ReleaseGlobal())
	return sess
}

// stdoutOf returns what run writes to os.Stdout.
func stdoutOf(t *testing.T, run func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	prev := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = prev })
	require.NoError(t, run())
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return ansi.Strip(string(out))
}

// TestSessionShowShowsADeferredCallFromItsResumeMarker swaps os.Stdout and
// sets the environment, so it must not run in parallel.
func TestSessionShowShowsADeferredCallFromItsResumeMarker(t *testing.T) {
	sess := sessionWithADeferredCall(t, t.TempDir())
	sessionShowCmd.SetContext(t.Context())

	out := stdoutOf(t, func() error { return runSessionShow(sessionShowCmd, []string{sess.ID}) })

	require.Contains(t, out, "Bash make · waiting for restart")
}

// TestSessionLastShowsADeferredCallFromItsResumeMarker swaps os.Stdout,
// sets the environment and changes directory, so it must not run in
// parallel.
func TestSessionLastShowsADeferredCallFromItsResumeMarker(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	sessionWithADeferredCall(t, dir)
	t.Chdir(dir)
	sessionLastCmd.SetContext(t.Context())

	out := stdoutOf(t, func() error { return runSessionLast(sessionLastCmd, nil) })

	require.Contains(t, out, "Bash make · waiting for restart")
}
