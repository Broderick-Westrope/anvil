package cmd

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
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
