package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

const oneComment = `[{"path":"a.go","line":3,"body":"name it after the domain"}]`

func runReviewSubmit(t *testing.T, stdin io.Reader, args ...string) (string, error) {
	t.Helper()
	cmd := &cobra.Command{Use: "submit", Args: reviewSubmitCmd.Args, RunE: reviewSubmitCmd.RunE, SilenceUsage: true, SilenceErrors: true}
	for _, name := range []string{"worktree", "branch", "data-dir", "cwd"} {
		cmd.Flags().String(name, "", "")
	}
	var out bytes.Buffer
	cmd.SetIn(stdin)
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

// serveAsPerson serves s and registers it in dataDir's run directory. It
// serves without the server's peer check, which counts this test process
// as an agent because it is the server's own process.
func serveAsPerson(t *testing.T, s *apiserver.Server, dataDir, chiefID string) {
	t.Helper()
	socketDir, err := os.MkdirTemp("", "rv")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "s.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	raw, err := json.Marshal(api.Endpoint{PID: os.Getpid(), Socket: socket, ChiefSessionIDs: []string{chiefID}, Protocol: api.Protocol})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(apiserver.RunDir(dataDir), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(apiserver.RunDir(dataDir), "1.json"), raw, 0o600))
}

func TestReviewSubmitReachesTheListeningChief(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows serves nothing yet (no named pipe), so discovery finds no listening window")
	}
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	serveAsPerson(t, apiserver.New(f.Context, f.Workspace, "test-build"), config.GlobalDataDir(), chief.ID)
	f.Provider.Enqueue(branchfixture.Response{Text: "noted", InputTokens: 10})

	worktree := t.TempDir()
	gitInit := exec.CommandContext(t.Context(), "git", "-C", worktree, "init", "-q", "-b", "feat/x")
	gitOut, err := gitInit.CombinedOutput()
	require.NoError(t, err, string(gitOut))

	out, err := runReviewSubmit(t, strings.NewReader(oneComment), "--worktree", worktree, "--branch", "feat/x")

	require.NoError(t, err)
	var got api.ReviewResult
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	require.Equal(t, chief.ID, got.SessionID, "no lead owns the branch and one chief listens, so the chief gets it")
	require.NotEmpty(t, got.TurnID)
}

func TestReviewSubmitRefusals(t *testing.T) {
	withRunDir := func(t *testing.T) string {
		dataDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "run"), 0o700))
		return dataDir
	}
	tests := map[string]struct {
		stdin   io.Reader
		dataDir func(t *testing.T) string
		branch  string
		wantErr string
	}{
		"garbled comments":       {stdin: strings.NewReader("{"), wantErr: "stdin must be a non-empty JSON array"},
		"no comments":            {stdin: strings.NewReader("[]"), wantErr: "stdin must be a non-empty JSON array"},
		"unreadable stdin":       {stdin: iotest.ErrReader(errors.New("stdin closed")), wantErr: "stdin closed"},
		"no listening instances": {wantErr: "no listening Anvil instances"},
		"no instance has a chief": {
			dataDir: withRunDir,
			wantErr: "no listening Anvil instance holds a chief",
		},
		"a worktree with no branch": {branch: "-", wantErr: "find the branch"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
			stdin := tc.stdin
			if stdin == nil {
				stdin = strings.NewReader(oneComment)
			}
			dataDir := t.TempDir()
			if tc.dataDir != nil {
				dataDir = tc.dataDir(t)
			}
			args := []string{"--worktree", t.TempDir(), "--data-dir", dataDir}
			if tc.branch != "-" {
				args = append(args, "--branch", "feat/x")
			}

			_, err := runReviewSubmit(t, stdin, args...)

			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestReviewSubmitOutsideARepoCantFindTheWorktree(t *testing.T) {
	t.Chdir(t.TempDir())

	_, err := runReviewSubmit(t, strings.NewReader(oneComment), "--branch", "feat/x", "--data-dir", t.TempDir())

	require.ErrorContains(t, err, "find the worktree")
}
