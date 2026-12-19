package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func newServeTestCommand(t *testing.T, globalData string, args ...string) *cobra.Command {
	t.Helper()
	isolateUser(t)
	t.Setenv("ANVIL_GLOBAL_DATA", globalData)
	wd, err := os.Getwd()
	require.NoError(t, err)
	t.Chdir(wd)
	c := &cobra.Command{}
	c.Flags().String("cwd", "", "")
	c.Flags().String("data-dir", "", "")
	c.Flags().Bool("chief", false, "")
	c.Flags().Bool("fresh", false, "")
	c.Flags().String("herdr-pane", "", "")
	c.Flags().Bool("check", false, "")
	c.Flags().String("bouncer", "", "")
	c.Flags().String("window-yolo", "", "")
	c.Flags().String("window-bouncer", "", "")
	require.NoError(t, c.ParseFlags(args))
	c.SetContext(t.Context())
	return c
}

func TestCommandTestsCantReachTheDevelopersCredentials(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	path := os.Getenv("PATH")
	for name, build := range map[string]func(t *testing.T) *cobra.Command{
		"serve": func(t *testing.T) *cobra.Command { return newServeTestCommand(t, t.TempDir()) },
		"root":  func(t *testing.T) *cobra.Command { return newRootTestCommand(t, t.TempDir()) },
	} {
		t.Run(name, func(t *testing.T) {
			build(t)

			require.NotEqual(t, home, os.Getenv("HOME"))
			require.NotEqual(t, path, os.Getenv("PATH"))
			require.NotEmpty(t, os.Getenv("ANVIL_GLOBAL_CONFIG"))
			require.NotEmpty(t, os.Getenv("XDG_CONFIG_HOME"))
		})
	}
}

func markChief(t *testing.T, dir string) session.Session {
	t.Helper()
	conn, err := db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	sess, err := session.NewService(db.New(conn), conn).CreateChiefSession(t.Context(), chiefTitle, dir)
	require.NoError(t, err)
	require.NoError(t, db.ReleaseGlobal())
	return sess
}

func realDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

func TestTheChiefHostClaimsTheChiefLeaseAndMovesToTheChiefsDirectory(t *testing.T) {
	globalData := t.TempDir()
	runDir := filepath.Join(globalData, "run")
	c := newServeTestCommand(t, globalData, "--chief", "--herdr-pane", "w1:p2")
	chiefDir := realDir(t)
	chief := markChief(t, chiefDir)

	claim, err := claimHost(c, runDir, "/bin/anvil", 0)

	require.NoError(t, err)
	t.Cleanup(claim.release)
	require.Equal(t, hostClaim{key: hosts.ChiefKey, dir: chiefDir, chiefSessionID: chief.ID}, hostClaim{key: claim.key, dir: claim.dir, chiefSessionID: claim.chiefSessionID})
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.Equal(t, chiefDir, wd)
	_, err = holdChiefLease(globalData, 0)
	require.ErrorIs(t, err, errChiefRunning)
	require.ErrorContains(t, err, "herdr pane w1:p2")
	require.True(t, hosts.Running(runDir, hosts.ChiefKey), "the chief lease is the chief host's lock")
}

func TestTheChiefHostRecordsItsClientsPanesAsTheChiefsHolder(t *testing.T) {
	logs := captureLogs(t)
	globalData := t.TempDir()
	c := newServeTestCommand(t, globalData, "--chief", "--herdr-pane", "w1:p2")
	markChief(t, realDir(t))
	claim, err := claimHost(c, filepath.Join(globalData, "run"), "/bin/anvil", 0)
	require.NoError(t, err)
	t.Cleanup(claim.release)

	claim.onPanes([]string{"w5:p1"})
	_, err = holdChiefLease(globalData, 0)
	require.ErrorContains(t, err, "attached in herdr pane w5:p1")

	claim.onPanes(nil)
	_, err = holdChiefLease(globalData, 0)
	require.ErrorContains(t, err, ", herdr pane w1:p2)", "with no client attached, the starting pane is named again")
	require.NotContains(t, logs.String(), "Failed to record")
}

func TestThePlainHostRecordsNoPanes(t *testing.T) {
	c := newServeTestCommand(t, t.TempDir(), "--cwd", realDir(t))
	claim, err := claimHost(c, filepath.Join(t.TempDir(), "run"), "/bin/anvil", 0)
	require.NoError(t, err)
	t.Cleanup(claim.release)
	require.Nil(t, claim.onPanes)
}

func TestTheChiefHostMovesTheChiefToCwd(t *testing.T) {
	globalData := t.TempDir()
	newDir := realDir(t)
	c := newServeTestCommand(t, globalData, "--chief", "--cwd", newDir)
	chief := markChief(t, realDir(t))

	claim, err := claimHost(c, filepath.Join(globalData, "run"), "/bin/anvil", 0)

	require.NoError(t, err)
	t.Cleanup(claim.release)
	require.Equal(t, newDir, claim.dir)
	require.Equal(t, chief.ID, claim.chiefSessionID)
}

func TestTheChiefHostStartsAFreshChief(t *testing.T) {
	globalData := t.TempDir()
	c := newServeTestCommand(t, globalData, "--chief", "--fresh")
	old := markChief(t, realDir(t))

	claim, err := claimHost(c, filepath.Join(globalData, "run"), "/bin/anvil", 0)

	require.NoError(t, err)
	t.Cleanup(claim.release)
	require.NotEmpty(t, claim.chiefSessionID)
	require.NotEqual(t, old.ID, claim.chiefSessionID)
}

func TestTheChiefHostRefusesWhatItCantStart(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone")
	tests := map[string]struct {
		args  []string
		setup func(t *testing.T, globalData string)
		want  string
	}{
		"--fresh without --chief": {args: []string{"--fresh"}, want: "using --fresh requires --chief"},
		"a held chief lease": {
			args: []string{"--chief"},
			setup: func(t *testing.T, globalData string) {
				lease, err := holdChiefLease(globalData, 0)
				require.NoError(t, err)
				t.Cleanup(lease.release)
			},
			want: errChiefRunning.Error(),
		},
		"a chief whose directory is gone": {
			args:  []string{"--chief"},
			setup: func(t *testing.T, _ string) { markChief(t, gone) },
			want:  "anvil --chief --cwd <dir>",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			globalData := t.TempDir()
			c := newServeTestCommand(t, globalData, tc.args...)
			if tc.setup != nil {
				tc.setup(t, globalData)
			}

			_, err := claimHost(c, filepath.Join(globalData, "run"), "/bin/anvil", 0)

			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestAChiefHostThatCantStartDropsTheLease(t *testing.T) {
	globalData := t.TempDir()
	c := newServeTestCommand(t, globalData, "--chief")
	markChief(t, filepath.Join(t.TempDir(), "gone"))

	_, err := claimHost(c, filepath.Join(globalData, "run"), "/bin/anvil", 0)

	require.Error(t, err)
	lease, err := holdChiefLease(globalData, 0)
	require.NoError(t, err)
	lease.release()
}

func TestAPlainHostClaimsTheLockForItsDirectory(t *testing.T) {
	globalData := t.TempDir()
	runDir := filepath.Join(globalData, "run")
	dir := realDir(t)
	c := newServeTestCommand(t, globalData, "--cwd", dir)

	claim, err := claimHost(c, runDir, "/bin/anvil", 0)

	require.NoError(t, err)
	t.Cleanup(claim.release)
	key := hosts.Key("/bin/anvil", "", dir)
	require.Equal(t, key, claim.key)
	require.Equal(t, dir, claim.dir)
	require.Empty(t, claim.chiefSessionID)
	require.True(t, hosts.Running(runDir, key))
}

func TestARestartedHostStartsAgainWithTheSameDirectoryAndYolo(t *testing.T) {
	globalData := t.TempDir()
	c := newServeTestCommand(t, globalData, "--cwd", "/work")
	c.Flags().Bool("debug", false, "")
	require.NoError(t, c.ParseFlags([]string{"--debug"}))

	args := hostRestartArgs(c, hostClaim{key: "k1", dir: "/work/repo"}, config.YoloFull, "")

	require.Equal(t, []string{"serve", "--cwd", "/work/repo", "--debug", "--yolo=full"}, args)
}

func TestARestartedChiefHostStartsAsTheChiefInItsPane(t *testing.T) {
	c := newServeTestCommand(t, t.TempDir(), "--chief", "--herdr-pane", "w1:p2")

	args := hostRestartArgs(c, hostClaim{key: hosts.ChiefKey, dir: "/chief"}, config.YoloOff, "")

	require.Equal(t, []string{"serve", "--chief", "--yolo=false", "--herdr-pane", "w1:p2"}, args)
}

func TestARestartedHostPassesAPaneOnlyAsTheChiefsPane(t *testing.T) {
	tests := map[string]struct {
		flags []string
		claim hostClaim
		want  []string
	}{
		"a chief host no pane started": {
			flags: []string{"--chief"},
			claim: hostClaim{key: hosts.ChiefKey, dir: "/chief"},
			want:  []string{"serve", "--chief", "--yolo=false"},
		},
		"a plain host given a pane": {
			flags: []string{"--cwd", "/work", "--herdr-pane", "w1:p2"},
			claim: hostClaim{key: "k1", dir: "/work/repo"},
			want:  []string{"serve", "--cwd", "/work/repo", "--yolo=false"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			c := newServeTestCommand(t, t.TempDir(), tc.flags...)

			args := hostRestartArgs(c, tc.claim, config.YoloOff, "")

			require.Equal(t, tc.want, args)
		})
	}
}

// Not parallel: it captures the default logger.
func TestAHostWithNothingToResumeReportsNoFailure(t *testing.T) {
	logs := captureLogs(t)
	a := &app.App{}

	resumeHost(t.Context(), a, "/work", true)
	resumeAfterReload(t.Context(), a)

	require.NotContains(t, logs.String(), "Failed to resume")
}

func TestServeCheckPassesWithoutStartingAHost(t *testing.T) {
	globalData := t.TempDir()
	c := newServeTestCommand(t, globalData, "--check")
	var out bytes.Buffer
	c.SetOut(&out)

	require.NoError(t, serveCmd.RunE(c, nil))

	require.Equal(t, strconv.Itoa(restart.CarryFormat)+"\n", out.String(), "a restart reads the carry format from the first line")

	_, err := os.Stat(filepath.Join(globalData, "run"))
	require.ErrorIs(t, err, os.ErrNotExist, "nothing was claimed or written")
}

func TestARestartedHostKeepsItsBouncerMode(t *testing.T) {
	c := newServeTestCommand(t, t.TempDir(), "--cwd", "/work")

	args := hostRestartArgs(c, hostClaim{key: "k1", dir: "/work/repo"}, config.YoloOff, permission.BouncerShadow)

	require.Equal(t, []string{"serve", "--cwd", "/work/repo", "--yolo=false", "--bouncer", "shadow"}, args)
}

type bouncerPerms struct {
	configured bool
	mode       permission.BouncerMode
}

func (p *bouncerPerms) PermissionBouncerConfigured() bool { return p.configured }

func (p *bouncerPerms) PermissionSetBouncerMode(mode permission.BouncerMode) { p.mode = mode }

func TestAHostStartsInTheBouncerModeItWasRestartedIn(t *testing.T) {
	tests := map[string]struct {
		configured bool
		flag       string
		want       permission.BouncerMode
		err        string
	}{
		"passed":             {configured: true, flag: "shadow", want: permission.BouncerShadow},
		"none passed":        {configured: true},
		"bouncer not set up": {flag: "enforce"},
		"unknown mode":       {configured: true, flag: "loud", err: `unknown bouncer mode "loud"`},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			c := newServeTestCommand(t, t.TempDir())
			require.NoError(t, c.Flags().Set("bouncer", tc.flag))
			perms := &bouncerPerms{configured: tc.configured}

			err := applyBouncerFlag(c, "bouncer", perms)

			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, perms.mode)
		})
	}
}

func TestAHostRefusesToRunFromAGoRunBuild(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		exe  string
		want string
	}{
		"a go run build":     {exe: filepath.Join(os.TempDir(), "go-build123", "b001", "exe", "anvil"), want: "a host can't run from a go run build; run standalone instead"},
		"an installed build": {exe: filepath.FromSlash("/usr/local/bin/anvil")},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := refuseGoRunHost(tc.exe)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.want)
		})
	}
}

// isolateUser gives a command test a home, config and PATH of its own, so
// the workspace it builds can't find the developer's credentials.
func isolateUser(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("ANVIL_GLOBAL_CONFIG", filepath.Join(home, ".config", "anvil"))
	t.Setenv("PATH", t.TempDir())
}

func TestAServedHostTurnsReadyAndStopsWhenItsContextEnds(t *testing.T) {
	skipWithoutHosts(t)
	globalData, err := os.MkdirTemp("", "serve")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(globalData) })
	notGoRun(t)
	t.Setenv("ANVIL_DISABLE_PROVIDER_AUTO_UPDATE", "1")
	dir := realDir(t)
	c := newServeTestCommand(t, globalData, "--cwd", dir)
	ctx, stop := context.WithCancel(t.Context())
	c.SetContext(ctx)
	exe, err := hostExecutable()
	require.NoError(t, err)
	runDir := filepath.Join(globalData, "run")
	key := hosts.Key(exe, "", dir)
	served := make(chan error, 1)

	go func() { served <- serveCmd.RunE(c, nil) }()

	var ep api.Endpoint
	deadline := time.After(30 * time.Second)
	for ready := false; !ready; {
		select {
		case err := <-served:
			t.Fatalf("the host ended before it was ready: %v", err)
		case <-deadline:
			t.Fatal("the host never turned ready")
		case <-time.After(10 * time.Millisecond):
		}
		ep, err = hosts.ReadEndpoint(runDir, key)
		ready = err == nil && ep.State == api.HostReady
	}
	require.Equal(t, os.Getpid(), ep.PID)
	require.Equal(t, dir, ep.WorkingDir)
	require.FileExists(t, ep.Socket)
	require.Never(t, func() bool { return len(served) > 0 }, 200*time.Millisecond, 10*time.Millisecond, "a ready host serves until told to stop")
	stop()
	select {
	case err := <-served:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the host didn't stop when its context ended")
	}
	_, err = hosts.ReadEndpoint(runDir, key)
	require.Error(t, err, "a stopped host removes its endpoint")
}

func TestAProcessPassedAnInstanceStartsAsItsRestart(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		passed reload.Passed
		want   carriedStart
	}{
		"started fresh":         {want: carriedStart{state: api.HostStarting}},
		"exec'd by a restart":   {passed: reload.Passed{InstanceID: "feedbeef", LockFD: 9}, want: carriedStart{resume: true, state: api.HostRestarting}},
		"passed only a lock fd": {passed: reload.Passed{LockFD: 9}, want: carriedStart{state: api.HostStarting}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.want, startFrom(tc.passed))
		})
	}
}

func TestAHostIsIdleOnlyWithNoRestartClientOrWork(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		restartIdle bool
		clients     int
		work        bool
		want        bool
	}{
		"nothing going on":  {restartIdle: true, want: true},
		"restarting":        {},
		"a client attached": {restartIdle: true, clients: 1},
		"work to do":        {restartIdle: true, work: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := false

			got := hostIdle(tc.restartIdle, tc.clients, func() bool { asked = true; return tc.work })

			require.Equal(t, tc.want, got)
			require.Equal(t, tc.restartIdle && tc.clients == 0, asked, "work is asked for only when nothing cheaper keeps the host up")
		})
	}
}
