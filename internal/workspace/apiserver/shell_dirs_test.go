package apiserver

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCommandDirsReadCdAndGitDashC(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the cases use unix paths")
	}
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	tests := map[string]struct {
		command string
		want    []string
	}{
		"cd then git":                {command: "cd /repo && git commit -m x", want: []string{"/repo"}},
		"cd twice":                   {command: "cd /repo && cd nested && git commit", want: []string{"/repo", "/repo/nested"}},
		"git -C, quoted":             {command: `git -C "/a b" commit -m x`, want: []string{"/a b"}},
		"relative cd":                {command: "cd sub; git log", want: []string{"/work/sub"}},
		"home":                       {command: "cd ~/notes && git commit", want: []string{filepath.Join(home, "notes")}},
		"from a substitution":        {command: `cd "$(wtp cd feat/x)" && git commit`},
		"from a variable":            {command: `git -C "$dir" commit`},
		"a variable, then a literal": {command: `git -C "$dir" -C /repo commit`, want: []string{"/repo"}},
		"no dirs":                    {command: "go test ./..."},
		"an escaped space":           {command: `cd /a\ b && git commit`, want: []string{"/a b"}},
		"-C after an option":         {command: "git -c a=b -C /repo commit", want: []string{"/repo"}},
		"-C as the last word":        {command: "git log -C"},
		"-C after the subcommand":    {command: "git commit -C HEAD~1"},
		"unparsable":                 {command: "cd ("},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, commandDirs("/work", tc.command))
		})
	}
}
