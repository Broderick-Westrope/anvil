package hosts_test

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/lock"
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

	release.Release()
	require.False(t, hosts.Running(runDir, key))
}

func TestASecondClaimForTheSameKeyIsRefused(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	key := hosts.Key("/usr/local/bin/anvil", "/data", "/work/repo")

	release, err := hosts.Claim(runDir, key)
	require.NoError(t, err)
	defer release.Release()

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

func TestAClaimWaitsOutAMomentaryProbe(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	probe, err := lock.TryFile(filepath.Join(runDir, "host-k.lock"))
	require.NoError(t, err)
	go func() {
		time.Sleep(30 * time.Millisecond)
		probe()
	}()

	release, err := hosts.Claim(runDir, "k")

	require.NoError(t, err)
	release.Release()
}

func TestConcurrentProbesNeverSeeAHost(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	var seen atomic.Bool
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				if hosts.Running(runDir, "k") {
					seen.Store(true)
				}
			}
		})
	}
	wg.Wait()

	require.False(t, seen.Load())
}

func TestTheChiefHostIsRunningWhileTheChiefLeaseIsHeld(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	runDir := filepath.Join(dataDir, "run")
	require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "locks"), 0o700))
	release, err := lock.TryFile(chiefLease(dataDir))
	require.NoError(t, err)

	require.True(t, hosts.Running(runDir, hosts.ChiefKey))

	release()
	require.False(t, hosts.Running(runDir, hosts.ChiefKey))
}

func TestResolveExecutableFollowsSymlinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "anvil")
	require.NoError(t, os.WriteFile(target, nil, 0o755))
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("can't make a symlink here: %v", err)
	}
	want, err := filepath.EvalSymlinks(target)
	require.NoError(t, err)

	require.Equal(t, want, hosts.ResolveExecutable(link))
	require.Equal(t, filepath.Join(dir, "gone"), hosts.ResolveExecutable(filepath.Join(dir, "gone")), "a path it can't resolve stays as it is")
}
