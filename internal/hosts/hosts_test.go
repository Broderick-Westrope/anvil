package hosts_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

func TestAHostIsRunningOnlyWhileItHoldsItsLock(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	key := hosts.Key("/usr/local/bin/anvil", "/data", "/work/repo")

	require.False(t, hosts.Running(runDir, key))

	release, err := hosts.Claim(runDir, key)
	require.NoError(t, err)
	require.True(t, hosts.Running(runDir, key))

	release()
	require.False(t, hosts.Running(runDir, key))
}

func TestASecondClaimForTheSameKeyIsRefused(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	key := hosts.Key("/usr/local/bin/anvil", "/data", "/work/repo")

	release, err := hosts.Claim(runDir, key)
	require.NoError(t, err)
	defer release()

	_, err = hosts.Claim(runDir, key)
	require.ErrorIs(t, err, hosts.ErrRunning)
}

func TestKeysDifferByExecutableDataDirAndDirectory(t *testing.T) {
	t.Parallel()
	base := hosts.Key("/bin/anvil", "/data", "/repo")
	keys := map[string]string{
		"executable": hosts.Key("/tmp/anvil-dev", "/data", "/repo"),
		"data dir":   hosts.Key("/bin/anvil", "/sandbox", "/repo"),
		"directory":  hosts.Key("/bin/anvil", "/data", "/repo/sub"),
	}
	for name, key := range keys {
		require.NotEqual(t, base, key, name)
	}
	require.Equal(t, base, hosts.Key("/bin/anvil", "/data", "/repo"))
}
