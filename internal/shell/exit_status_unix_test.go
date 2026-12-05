//go:build unix

package shell

import (
	"io"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
	"mvdan.cc/sh/v3/interp"
)

func TestExitStatusFromError(t *testing.T) {
	t.Parallel()

	signalled := exec.CommandContext(t.Context(), "sh", "-c", "kill -TERM $$").Run()
	require.Equal(t, interp.ExitStatus(143), exitStatusFromError(t.Context(), io.Discard, signalled))

	exited := exec.CommandContext(t.Context(), "sh", "-c", "exit 3").Run()
	require.Equal(t, interp.ExitStatus(3), exitStatusFromError(t.Context(), io.Discard, exited))
}
