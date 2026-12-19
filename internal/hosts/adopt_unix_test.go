//go:build !windows

package hosts_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestAHostAdoptsTheLockItsPredecessorPassed(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k1")
	require.NoError(t, err)
	passed, err := held.Pass()
	require.NoError(t, err)
	inherited, err := unix.Dup(int(passed))
	require.NoError(t, err)

	adopted, err := hosts.Adopt(runDir, "k1", inherited)

	require.NoError(t, err)
	require.True(t, hosts.Running(runDir, "k1"))
	adopted.Release()
	require.False(t, hosts.Running(runDir, "k1"), "the adopted lock is the one its predecessor held")
}

func TestAHostRefusesTheLockOfAnotherKey(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k1")
	require.NoError(t, err)
	other, err := hosts.Claim(runDir, "k2")
	require.NoError(t, err)
	t.Cleanup(other.Release)
	passed, err := held.Pass()
	require.NoError(t, err)

	_, err = hosts.Adopt(runDir, "k2", int(passed))

	require.Error(t, err)
}
