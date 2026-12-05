//go:build unix

package tools

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRgFoundNothing(t *testing.T) {
	t.Parallel()

	exitWith := func(code string) error {
		return exec.CommandContext(t.Context(), "sh", "-c", "exit "+code).Run()
	}

	require.True(t, rgFoundNothing(exitWith("1")))
	require.False(t, rgFoundNothing(exitWith("2")))
	require.False(t, rgFoundNothing(errors.New("ripgrep not found")))
	require.False(t, rgFoundNothing(nil))
}
