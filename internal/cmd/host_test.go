package cmd

import (
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestAHostStartsWithTheClientEnvironmentMinusPaneAndRunState(t *testing.T) {
	t.Parallel()
	environ := []string{
		"PATH=/nix/bin:/usr/bin",
		"SSH_AUTH_SOCK=/tmp/agent.sock",
		"HERDR_PANE_ID=w1:p2",
		"HERDR_TAB_ID=w1:t1",
		"HERDR_SOCKET_PATH=/tmp/herdr.sock",
		"ANVIL_RELOAD_HANDOFF=/tmp/h.json",
		"ANVIL_ROOT_SESSION_ID=abc",
		"ANVIL_STANDALONE=1",
		"ANVIL_GLOBAL_DATA=/sandbox/data",
		"TMUX_PANE=%3",
		"WEZTERM_PANE=4",
		"KITTY_WINDOW_ID=5",
		"ITERM_SESSION_ID=w0t0p0",
		"TERM_SESSION_ID=abc",
	}

	c := hostCommand(hostSpawn{executable: "/bin/anvil", dir: "/work/repo", environ: environ})

	require.Equal(t, []string{
		"PATH=/nix/bin:/usr/bin",
		"SSH_AUTH_SOCK=/tmp/agent.sock",
		"ANVIL_GLOBAL_DATA=/sandbox/data",
	}, c.Env)
}

func TestAHostStartsAsServeInItsDirectory(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		spawn hostSpawn
		want  []string
	}{
		"plain": {
			spawn: hostSpawn{executable: "/bin/anvil", dir: "/work/repo"},
			want:  []string{"/bin/anvil", "serve", "--cwd", "/work/repo"},
		},
		"data dir and debug": {
			spawn: hostSpawn{executable: "/bin/anvil", dir: "/work/repo", dataDir: "/d", debug: true},
			want:  []string{"/bin/anvil", "serve", "--cwd", "/work/repo", "--data-dir", "/d", "--debug"},
		},
		"chief": {
			spawn: hostSpawn{executable: "/bin/anvil", dir: "/work/repo", dataDir: "/d", chief: &chiefSpawn{}},
			want:  []string{"/bin/anvil", "serve", "--chief", "--data-dir", "/d"},
		},
		"fresh chief moved from a herdr pane": {
			spawn: hostSpawn{
				executable: "/bin/anvil", dir: "/work/repo",
				chief: &chiefSpawn{fresh: true, moveTo: "/work/new", herdrPane: "w1:p2"},
			},
			want: []string{"/bin/anvil", "serve", "--chief", "--fresh", "--cwd", "/work/new", "--herdr-pane", "w1:p2"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := hostCommand(tc.spawn)
			require.Equal(t, tc.want, c.Args)
			require.Equal(t, "/work/repo", c.Dir)
			require.Nil(t, c.Stdin)
		})
	}
}

func TestAHostDigestsTheSameEnvironmentAsTheClientThatStartsIt(t *testing.T) {
	t.Parallel()
	environ := []string{
		"PATH=/usr/bin", "AWS_PROFILE=dev", "HERDR_PANE_ID=w1:p2", "ANVIL_ROOT_SESSION_ID=abc",
	}

	c := hostCommand(hostSpawn{executable: "/bin/anvil", dir: "/work/repo", environ: environ})

	require.Equal(t, hosts.EnvDigest(environ), hosts.EnvDigest(c.Env))
}

func TestABareAnvilIsAHostClientUnlessStandalone(t *testing.T) {
	onHostOS := runtime.GOOS != "windows"
	tests := map[string]struct {
		standalone bool
		env        map[string]string
		want       bool
	}{
		"by default":                 {want: onHostOS},
		"with --standalone":          {standalone: true, want: false},
		"with ANVIL_STANDALONE=1":    {env: map[string]string{"ANVIL_STANDALONE": "1"}, want: false},
		"with ANVIL_STANDALONE=0":    {env: map[string]string{"ANVIL_STANDALONE": "0"}, want: onHostOS},
		"with the old ANVIL_HOSTS=1": {env: map[string]string{"ANVIL_HOSTS": "1"}, want: onHostOS},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			notGoRun(t)
			t.Setenv("ANVIL_STANDALONE", "")
			t.Setenv("ANVIL_HOSTS", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			require.Equal(t, tc.want, hostsEnabled(tc.standalone))
		})
	}
}

// notGoRun points the go run build roots away from the test binary, which
// go test builds where go run would.
func notGoRun(t *testing.T) {
	t.Helper()
	t.Setenv("GOTMPDIR", "")
	t.Setenv("TMPDIR", t.TempDir())
}

func TestAGoRunBuildRunsStandalone(t *testing.T) {
	exe, err := os.Executable()
	require.NoError(t, err)
	if _, err := reload.Executable(); !errors.Is(err, reload.ErrGoRun) {
		t.Skipf("the test binary %s isn't where go run builds", exe)
	}
	t.Setenv("ANVIL_STANDALONE", "")

	require.False(t, hostsEnabled(false))
}

func TestAClientThatMayNotStartAHostRunsStandaloneWhenNoneRuns(t *testing.T) {
	tests := map[string]func(c *cobra.Command) error{
		"plain": func(c *cobra.Command) error { return runHostClient(c, "", false) },
		"chief": func(c *cobra.Command) error { return runChiefHostClient(c, chiefFlags{chief: true}) },
	}
	for name, run := range tests {
		t.Run(name, func(t *testing.T) {
			globalData := t.TempDir()
			c := newServeTestCommand(t, globalData, "--cwd", realDir(t))
			c.SetIn(strings.NewReader(""))
			c.SetOut(io.Discard)
			var stderr strings.Builder
			c.SetErr(&stderr)

			err := run(c)

			require.ErrorIs(t, err, errStandalone)
			require.Contains(t, stderr.String(), "running standalone")
			entries, _ := os.ReadDir(apiserver.RunDir(globalData))
			for _, e := range entries {
				require.NotContains(t, e.Name(), ".start.log", "no host was started")
			}
		})
	}
}
