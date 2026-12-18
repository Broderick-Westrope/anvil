//go:build !windows

package hosts_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

func TestAHostAdoptsTheLockItsPredecessorPassed(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k1")
	require.NoError(t, err)
	t.Cleanup(held.Release)

	adopted, err := hosts.Adopt(runDir, "k1", int(held.Fd()))

	require.NoError(t, err)
	require.Equal(t, held.Fd(), adopted.Fd())
	require.True(t, hosts.Running(runDir, "k1"))
}

func TestAHostRefusesTheLockOfAnotherKey(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k1")
	require.NoError(t, err)
	t.Cleanup(held.Release)
	other, err := hosts.Claim(runDir, "k2")
	require.NoError(t, err)
	t.Cleanup(other.Release)

	_, err = hosts.Adopt(runDir, "k2", int(held.Fd()))

	require.Error(t, err)
}
