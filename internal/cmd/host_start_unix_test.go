//go:build !windows

package cmd

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAStartedHostThatExitsAtOnceCountsAsAFailedStart(t *testing.T) {
	t.Parallel()
	starts := newHostStarts(time.Now)
	// sh can't open a script named serve, so it exits at once.
	spawn := hostSpawn{executable: "/bin/sh", dir: t.TempDir(), starts: starts}

	for range maxFailedStarts {
		started, err := startHost(spawn, filepath.Join(t.TempDir(), "k.start.log"))
		require.NoError(t, err)
		select {
		case <-started.Exited:
		case <-time.After(5 * time.Second):
			t.Fatal("the host never exited")
		}
	}

	require.True(t, starts.failing())
}
