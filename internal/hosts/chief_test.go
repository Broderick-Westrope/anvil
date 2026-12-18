package hosts_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/lock"
	"github.com/stretchr/testify/require"
)

// holdChiefLease plays the part of a chief host's lease, returning the run
// dir its endpoint goes in.
func holdChiefLease(t *testing.T, dataDir string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(hosts.ChiefLock(dataDir)), 0o700))
	release, err := lock.TryFile(hosts.ChiefLock(dataDir))
	require.NoError(t, err)
	t.Cleanup(release)
	runDir := filepath.Join(dataDir, "run")
	require.NoError(t, os.MkdirAll(runDir, 0o700))
	return runDir
}

func refuseStart(t *testing.T) func() (hosts.Started, error) {
	t.Helper()
	return func() (hosts.Started, error) {
		t.Error("Ensure started a host")
		return hosts.Started{}, errors.New("unexpected start")
	}
}

func TestTheChiefLockIsTheChiefLease(t *testing.T) {
	t.Parallel()
	require.Equal(t, filepath.Join("/data", "locks", "chief.lock"), hosts.ChiefLock("/data"))
}

func TestEnsureFindsTheChiefHostByTheChiefLease(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	runDir := holdChiefLease(t, dataDir)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: hosts.ChiefKey, Socket: "/chief.sock", State: api.HostReady}))

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: hosts.ChiefKey, LockPath: hosts.ChiefLock(dataDir),
		Timeout: 2 * time.Second, Start: refuseStart(t),
	})

	require.NoError(t, err)
	require.Equal(t, "/chief.sock", ep.Socket)
}
