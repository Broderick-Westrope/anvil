//go:build !windows

package cmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

func TestAStartedHostThatExitsBeforeReadyIsntCountedByItsExit(t *testing.T) {
	t.Parallel()
	starts := newHostStarts(time.Now)
	spawn := hostSpawn{executable: "/bin/sh", dir: t.TempDir(), starts: starts}

	for range maxFailedStarts {
		started, err := startHost(spawn, filepath.Join(t.TempDir(), "k.start.log"))
		require.NoError(t, err)
		waitExited(t, started)
	}

	require.False(t, starts.failing(), "Ensure's ErrStartFailed is what counts it")
}

func TestAStartedHostThatCrashesSoonAfterReadyCountsAsAFailedStart(t *testing.T) {
	t.Parallel()
	starts := newHostStarts(time.Now)
	dir := t.TempDir()
	exe := filepath.Join(dir, "crash")
	gate := filepath.Join(dir, "gate")
	require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\nwhile [ ! -f \"$GATE\" ]; do sleep 0.01; done\nexit 2\n"), 0o700))
	spawn := hostSpawn{executable: exe, dir: dir, starts: starts, environ: []string{"GATE=" + gate, "PATH=" + os.Getenv("PATH")}}

	for i := range maxFailedStarts {
		started, err := startHost(spawn, filepath.Join(dir, "k.start.log"))
		require.NoError(t, err)
		started.Ready()
		require.NoError(t, os.WriteFile(gate, nil, 0o600))
		waitExited(t, started)
		require.NoError(t, os.Remove(gate), "start %d", i)
	}

	require.True(t, starts.failing())
}

func waitExited(t *testing.T, started hosts.Started) {
	t.Helper()
	select {
	case <-started.Exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the host never exited")
	}
}
