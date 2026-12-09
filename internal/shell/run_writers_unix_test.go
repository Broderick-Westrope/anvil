//go:build unix

package shell_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

func TestRunPipelineSharesWriter(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	_ = shell.Run(t.Context(), shell.RunOptions{
		Command: "ls /nonexistent-a | ls /nonexistent-b",
		Cwd:     t.TempDir(),
		Env:     os.Environ(),
		Stderr:  &stderr,
	})
	require.Contains(t, stderr.String(), "nonexistent-a")
	require.Contains(t, stderr.String(), "nonexistent-b")
}

func TestRunChildWritesToFile(t *testing.T) {
	t.Parallel()
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	require.NoError(t, err)
	defer out.Close()
	err = shell.Run(t.Context(), shell.RunOptions{
		Command: `/bin/sh -c 'if test -f /dev/stdout; then echo file; else echo pipe; fi'`,
		Cwd:     t.TempDir(),
		Env:     os.Environ(),
		Stdout:  out,
	})
	require.NoError(t, err)
	got, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	require.Equal(t, "file\n", string(got))
}
