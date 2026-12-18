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
	"github.com/Broderick-Westrope/anvil/internal/hosts"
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

// serveChiefHost serves s as the chief host, holding the chief lease and
// writing the chief host's endpoint in dataDir's run directory. It serves
// without the server's peer check, which counts this test process as an
// agent because it is the server's own process.
func serveChiefHost(t *testing.T, s *apiserver.Server, dataDir, chiefID string) {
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
	runDir := apiserver.RunDir(dataDir)
	require.NoError(t, os.MkdirAll(runDir, 0o700))
	held, err := hosts.Claim(runDir, hosts.ChiefKey)
	require.NoError(t, err)
	t.Cleanup(held.Release)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{
		PID: os.Getpid(), Socket: socket, Key: hosts.ChiefKey, State: api.HostReady,
		ChiefSessionIDs: []string{chiefID}, Protocol: api.Protocol,
	}))
}

func TestReviewSubmitReachesTheChiefHost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows runs no hosts (no named pipe)")
	}
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	serveChiefHost(t, apiserver.New(f.Context, f.Workspace, "test-build"), config.GlobalDataDir(), chief.ID)
	f.Provider.Enqueue(branchfixture.Response{Text: "noted", InputTokens: 10})

	worktree := t.TempDir()
	gitInit := exec.CommandContext(t.Context(), "git", "-C", worktree, "init", "-q", "-b", "feat/x")
	gitOut, err := gitInit.CombinedOutput()
	require.NoError(t, err, string(gitOut))

	out, err := runReviewSubmit(t, strings.NewReader(oneComment), "--worktree", worktree, "--branch", "feat/x")

	require.NoError(t, err)
	var got api.ReviewResult
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	require.Equal(t, chief.ID, got.SessionID, "no lead owns the branch and the chief host runs, so the chief gets it")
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
		"garbled comments": {stdin: strings.NewReader("{"), wantErr: "stdin must be a non-empty JSON array"},
		"no comments":      {stdin: strings.NewReader("[]"), wantErr: "stdin must be a non-empty JSON array"},
		"unreadable stdin": {stdin: iotest.ErrReader(errors.New("stdin closed")), wantErr: "stdin closed"},
		"no host has run":  {wantErr: "no Anvil host runs"},
		"no host has a chief": {
			dataDir: withRunDir,
			wantErr: "no chief host runs; start one with anvil --chief",
		},
		"the chief host's lease is free": {
			dataDir: func(t *testing.T) string {
				dataDir := withRunDir(t)
				require.NoError(t, hosts.WriteEndpoint(apiserver.RunDir(dataDir), api.Endpoint{
					PID: os.Getpid(), Key: hosts.ChiefKey, State: api.HostReady, ChiefSessionIDs: []string{"c1"},
				}))
				return dataDir
			},
			wantErr: "no chief host runs; start one with anvil --chief",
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
