//go:build !windows

package cmd

import (
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTerminationWatchReportsSIGTERM(t *testing.T) {
	watch := watchTermination()
	defer watch.Stop()
	require.False(t, watch.Received())
	require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
	require.Eventually(t, watch.Received, 5*time.Second, 10*time.Millisecond)
	require.True(t, watch.Received(), "stays true once a signal has arrived")
}

func TestAHostSurvivesSIGHUPWithoutPassingItsIgnoreToChildren(t *testing.T) {
	_, stop := hostSignals()
	defer stop()
	require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGHUP))
	out, err := exec.CommandContext(t.Context(), "sh", "-c", "kill -HUP $$; echo survived").Output()
	require.Error(t, err, "a child must get the default SIGHUP action")
	require.Empty(t, string(out))
}
