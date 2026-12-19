package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// runRoot runs the root command's RunE with args on a command of its own,
// so flag values don't carry over between tests, against a global data
// directory of its own.
func runRoot(t *testing.T, globalData string, args ...string) error {
	t.Helper()
	return rootCmd.RunE(newRootTestCommand(t, globalData, args...), nil)
}

// newRootTestCommand is the command runRoot runs, for a test that reads its
// flags afterwards.
func newRootTestCommand(t *testing.T, globalData string, args ...string) *cobra.Command {
	t.Helper()
	isolateUser(t)
	t.Setenv("ANVIL_GLOBAL_DATA", globalData)
	c := &cobra.Command{}
	c.Flags().String("session", "", "")
	c.Flags().Bool("continue", false, "")
	c.Flags().Bool("there", false, "")
	c.Flags().Bool("chief", false, "")
	c.Flags().Bool("fresh", false, "")
	c.Flags().String("cwd", "", "")
	c.Flags().Bool("standalone", false, "")
	require.NoError(t, c.ParseFlags(args))
	c.SetContext(t.Context())
	return c
}

func TestRootRefusesWhatItCantStart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	missing := filepath.Join(t.TempDir(), "missing")
	tests := map[string]struct {
		args []string
		want string
	}{
		"--there alone":             {args: []string{"--there"}, want: "--there requires --session or --continue"},
		"--fresh alone":             {args: []string{"--fresh"}, want: "using --fresh requires --chief"},
		"a missing --cwd":           {args: []string{"--cwd", missing}, want: "failed to change directory: chdir " + missing},
		"--chief with a file --cwd": {args: []string{"--chief", "--cwd", file}, want: "can't move the chief to " + file + ": not a directory"},
		"--chief with a missing --cwd": {
			args: []string{"--chief", "--cwd", missing},
			want: "can't move the chief to " + missing + ": not a directory",
		},
	}
	for mode, modeArgs := range map[string][]string{"hosts": nil, "standalone": {"--standalone"}} {
		for name, tc := range tests {
			t.Run(mode+"/"+name, func(t *testing.T) {
				t.Setenv("ANVIL_STANDALONE", "")
				err := runRoot(t, t.TempDir(), append(tc.args, modeArgs...)...)
				require.ErrorContains(t, err, tc.want)
			})
		}
	}
}

func TestAStandaloneRootOpensItsOwnWorkspace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the process-wide log keeps the workspace's anvil.log open, so Windows can't remove the directory")
	}
	t.Setenv("ANVIL_STANDALONE", "")
	dir := t.TempDir()
	t.Chdir(dir)

	err := runRoot(t, t.TempDir(), "--standalone", "--session", "nope", "--cwd", dir)

	require.EqualError(t, err, "session not found: nope")
	require.DirExists(t, filepath.Join(dir, ".anvil"), "the workspace it opened keeps its data in the directory")
}

func TestRootChiefRefusesWhileAnotherHoldsTheLease(t *testing.T) {
	globalData := t.TempDir()
	lease, err := holdChiefLease(globalData, 0)
	require.NoError(t, err)
	t.Cleanup(lease.release)

	err = runRoot(t, globalData, "--chief", "--standalone")

	require.ErrorIs(t, err, errChiefRunning)
}

func TestRootChiefOpensTheMarkedChiefInItsDirectory(t *testing.T) {
	globalData := t.TempDir()
	t.Setenv("ANVIL_GLOBAL_DATA", globalData)
	gone := filepath.Join(t.TempDir(), "gone")
	conn, err := db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	sessions := session.NewService(db.New(conn), conn)
	_, err = sessions.CreateChiefSession(t.Context(), chiefTitle, gone)
	require.NoError(t, err)
	_, err = sessions.Create(t.Context(), "other", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, db.ReleaseGlobal())

	err = runRoot(t, globalData, "--chief", "--standalone")

	require.EqualError(t, err, "the chief session's working directory no longer exists: "+gone+
		"\nUse anvil --chief --cwd <dir> to move the chief session to another directory")
	data, err := os.ReadFile(filepath.Join(globalData, "chief.json"))
	require.NoError(t, err)
	var holder chiefHolder
	require.NoError(t, json.Unmarshal(data, &holder))
	require.Equal(t, os.Getpid(), holder.Pid)
	require.Equal(t, gone, holder.WorkingDir)
}

func TestResolveChiefSessionMovesTheChiefToCwd(t *testing.T) {
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	want, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	sess, err := resolveChiefSession(t.Context(), chiefFlags{chief: true, cwd: link})

	require.NoError(t, err)
	require.Equal(t, want, sess.WorkingDir)
	require.NotEmpty(t, sess.ID)
}

// The chief's workspace follows --cwd after --there has moved into the
// chief session's directory, so a --cwd given as a symlink or relative path
// must be replaced by the resolved directory the chief moved to.
func TestRootChiefPointsCwdAtTheDirectoryTheChiefMovedTo(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test can't change into")
	}
	locked := filepath.Join(t.TempDir(), "locked")
	require.NoError(t, os.Mkdir(locked, 0o755))
	want, err := filepath.EvalSymlinks(locked)
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(locked, link))
	// The chdir into the chief's directory fails, so the run stops right
	// after the --cwd flag is rewritten instead of opening a workspace.
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	c := newRootTestCommand(t, t.TempDir(), "--chief", "--cwd", link, "--standalone")
	err = rootCmd.RunE(c, nil)

	require.ErrorContains(t, err, "failed to change to session working directory")
	got, err := c.Flags().GetString("cwd")
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestOpenChiefRecordsTheHolderWithTheHerdrPaneItIsGiven(t *testing.T) {
	globalData := t.TempDir()
	t.Setenv("ANVIL_GLOBAL_DATA", globalData)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	lease, sess, err := openChief(t.Context(), globalData, chiefFlags{chief: true, cwd: dir}, "w1:p2", 0)

	require.NoError(t, err)
	t.Cleanup(lease.release)
	require.Equal(t, dir, sess.WorkingDir)
	data, err := os.ReadFile(filepath.Join(globalData, "chief.json"))
	require.NoError(t, err)
	var holder chiefHolder
	require.NoError(t, json.Unmarshal(data, &holder))
	require.Equal(t, os.Getpid(), holder.Pid)
	require.Equal(t, dir, holder.WorkingDir)
	require.Equal(t, "w1:p2", holder.HerdrPane)
	require.WithinDuration(t, time.Now(), holder.StartedAt, time.Minute)
}

func TestOpenChiefDropsTheLeaseWhenTheChiefCantOpen(t *testing.T) {
	globalData := t.TempDir()
	t.Setenv("ANVIL_GLOBAL_DATA", globalData)
	missing := filepath.Join(t.TempDir(), "missing")

	_, _, err := openChief(t.Context(), globalData, chiefFlags{chief: true, cwd: missing}, "", 0)

	require.ErrorContains(t, err, "not a directory")
	lease, err := holdChiefLease(globalData, 0)
	require.NoError(t, err)
	lease.release()
}
