package shell

import (
	"bytes"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGitCommandsThatCommitTagTheirReflogEntriesWithTheRootSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the tag rides on the unix exec handler")
	}
	t.Parallel()
	var stdout, stderr bytes.Buffer
	env := append(os.Environ(), "ANVIL_ROOT_SESSION_ID=lead-1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	err := Run(t.Context(), RunOptions{
		Command: `git init -q -b main && git commit -q --allow-empty -m one &&
git checkout -q -b side && git -c core.abbrev=12 commit -q --allow-empty -m two &&
git checkout -q main && git checkout -q - && git reflog --format=%gs HEAD`,
		Cwd:    t.TempDir(),
		Env:    env,
		Stdout: &stdout,
		Stderr: &stderr,
	})

	require.NoError(t, err, stderr.String())
	require.Equal(t, []string{
		"checkout: moving from main to side",
		"checkout: moving from side to main",
		"commit anvil[lead-1]: two",
		"checkout: moving from main to side",
		"commit anvil[lead-1]: one",
	}, strings.Split(strings.TrimSpace(stdout.String()), "\n"), "checkouts keep git's own messages, so git checkout - still works")
}

func TestGitInvocationSkipsGlobalOptions(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		args []string
		want string
		dirs []string
	}{
		"plain":          {args: []string{"commit", "-m", "x"}, want: "commit"},
		"-C and -c":      {args: []string{"-C", "/repo", "-c", "a=b", "rebase", "main"}, want: "rebase", dirs: []string{"/repo"}},
		"joined options": {args: []string{"--git-dir=/g", "--no-pager", "merge"}, want: "merge"},
		"split git dir":  {args: []string{"--git-dir", "/g", "--work-tree", "/w", "cherry-pick", "x"}, want: "cherry-pick"},
		"options only":   {args: []string{"--version"}},
		"dangling -C":    {args: []string{"-C"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dirs, got := GitInvocation(tc.args)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.dirs, dirs)
		})
	}
}

func TestTheTagLeavesOtherCommandsAndAShellsOwnReflogActionAlone(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the tag rides on the unix exec handler")
	}
	tests := map[string]struct {
		env     []string
		command string
		want    string
	}{
		"a command that isn't git": {command: `sh -c 'printf %s "$GIT_REFLOG_ACTION"' commit`},
		"a shell that sets its own action": {
			env:     []string{"GIT_REFLOG_ACTION=mine"},
			command: `git init -q -b main && git commit -q --allow-empty -m one && git reflog --format=%gs HEAD`,
			want:    "mine: one",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			env := append(os.Environ(), "ANVIL_ROOT_SESSION_ID=lead-1", "GIT_CONFIG_GLOBAL=/dev/null",
				"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
			err := Run(t.Context(), RunOptions{Command: tc.command, Cwd: t.TempDir(), Env: append(env, tc.env...), Stdout: &stdout, Stderr: &stderr})

			require.NoError(t, err, stderr.String())
			require.Equal(t, tc.want, strings.TrimSpace(stdout.String()))
		})
	}
}
