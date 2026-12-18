package session_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestASessionIsInADirectoryWhetherItsPathIsResolvedOrNot(t *testing.T) {
	t.Parallel()
	real, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(real, link))
	tests := map[string]struct {
		workingDir string
		want       bool
	}{
		"resolved":       {workingDir: real, want: true},
		"through a link": {workingDir: link, want: true},
		"trailing slash": {workingDir: real + "/", want: true},
		"another dir":    {workingDir: t.TempDir(), want: false},
		"a gone dir":     {workingDir: filepath.Join(real, "gone"), want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, session.Session{WorkingDir: tc.workingDir}.InDir(real))
		})
	}
}
