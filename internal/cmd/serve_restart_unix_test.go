//go:build !windows

package cmd

import (
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// inherit passes claim's host lock as a restart does and returns the
// descriptor the exec'd process would find it at.
func inherit(t *testing.T, claim hostClaim) int {
	t.Helper()
	fd, err := claim.pass()
	require.NoError(t, err)
	inherited, err := unix.Dup(int(fd))
	require.NoError(t, err)
	return inherited
}

func TestAPlainHostARestartStartedAdoptsTheHostLockItWasPassed(t *testing.T) {
	globalData := t.TempDir()
	runDir := filepath.Join(globalData, "run")
	dir := realDir(t)
	first, err := claimHost(newServeTestCommand(t, globalData, "--cwd", dir), runDir, "/bin/anvil", 0)
	require.NoError(t, err)
	t.Cleanup(first.release)

	next, err := claimHost(newServeTestCommand(t, globalData, "--cwd", dir), runDir, "/bin/anvil", inherit(t, first))

	require.NoError(t, err)
	t.Cleanup(next.release)
	require.Equal(t, first.key, next.key)
	require.Equal(t, dir, next.dir)
	require.True(t, hosts.Running(runDir, next.key))
}

func TestTheChiefHostARestartStartedAdoptsTheChiefLeaseItWasPassed(t *testing.T) {
	globalData := t.TempDir()
	runDir := filepath.Join(globalData, "run")
	c := newServeTestCommand(t, globalData, "--chief")
	chief := markChief(t, realDir(t))
	first, err := claimHost(c, runDir, "/bin/anvil", 0)
	require.NoError(t, err)
	t.Cleanup(first.release)

	next, err := claimHost(newServeTestCommand(t, globalData, "--chief"), runDir, "/bin/anvil", inherit(t, first))

	require.NoError(t, err)
	t.Cleanup(next.release)
	require.Equal(t, hosts.ChiefKey, next.key)
	require.Equal(t, chief.ID, next.chiefSessionID)
	_, err = takeChiefLease(globalData)
	require.ErrorIs(t, err, errChiefRunning)
}

func TestAHostRefusesAPassedDescriptorThatIsntItsLock(t *testing.T) {
	globalData := t.TempDir()
	runDir := filepath.Join(globalData, "run")
	other, err := claimHost(newServeTestCommand(t, globalData, "--cwd", realDir(t)), runDir, "/bin/anvil", 0)
	require.NoError(t, err)
	t.Cleanup(other.release)

	_, err = claimHost(newServeTestCommand(t, globalData, "--cwd", realDir(t)), runDir, "/bin/anvil", inherit(t, other))

	require.ErrorContains(t, err, "adopt lock")
}
