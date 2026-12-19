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

// chiefLease is the chief lease's lock file, which the chief host holds.
func chiefLease(dataDir string) string {
	return filepath.Join(dataDir, "locks", "chief.lock")
}

func holdChiefLease(t *testing.T, dataDir string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(chiefLease(dataDir)), 0o700))
	release, err := lock.TryFile(chiefLease(dataDir))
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

func TestEnsureFindsTheChiefHostByTheChiefLease(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	runDir := holdChiefLease(t, dataDir)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: hosts.ChiefKey, Socket: "/chief.sock", State: api.HostReady}))

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: hosts.ChiefKey,
		Timeout: 2 * time.Second, Start: refuseStart(t),
	})

	require.NoError(t, err)
	require.Equal(t, "/chief.sock", ep.Socket)
}

func TestEnsureEndsAtOnceWhenVerifyRefusesAHeldLockWithNoReadyHost(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	runDir := holdChiefLease(t, dataDir)
	foreign := errors.New("held by a standalone chief")
	var sawReady []bool
	begun := time.Now()

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: hosts.ChiefKey,
		Timeout: 5 * time.Second, Start: refuseStart(t),
		Verify: func(_ api.Endpoint, ready bool) error {
			sawReady = append(sawReady, ready)
			return foreign
		},
	})

	require.ErrorIs(t, err, foreign)
	require.Less(t, time.Since(begun), 2*time.Second)
	require.Equal(t, []bool{false}, sawReady)
}

func TestEnsureEndsWhenVerifyRefusesAReadyHost(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	runDir := holdChiefLease(t, dataDir)
	want := api.Endpoint{Key: hosts.ChiefKey, Socket: "/chief.sock", State: api.HostReady}
	require.NoError(t, hosts.WriteEndpoint(runDir, want))
	refused := errors.New("can't start a fresh chief while it runs")
	var saw []api.Endpoint

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: hosts.ChiefKey,
		Timeout: 2 * time.Second, Start: refuseStart(t),
		Verify: func(ep api.Endpoint, ready bool) error {
			require.True(t, ready)
			saw = append(saw, ep)
			return refused
		},
	})

	require.ErrorIs(t, err, refused)
	require.Equal(t, []api.Endpoint{want}, saw)
}

func TestVerifyIsNotAskedAboutAHostEnsureStarts(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	var stop func()
	defer func() { stop() }()

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			stop = fakeHost(t, runDir, "k", 20*time.Millisecond)
			return hosts.Started{Exited: make(chan error), Kill: func() {}}, nil
		},
		Verify: func(api.Endpoint, bool) error { return errors.New("verified a host Ensure started") },
	})

	require.NoError(t, err)
}

func TestAPlainClientInTheChiefsDirectoryStartsItsOwnHost(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	runDir := holdChiefLease(t, dataDir)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{
		Key: hosts.ChiefKey, Socket: "/chief.sock", WorkingDir: "/work/repo", State: api.HostReady,
	}))
	key := hosts.Key("/bin/anvil", dataDir, "/work/repo")
	require.NotEqual(t, hosts.ChiefKey, key)
	var stop func()
	defer func() { stop() }()

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: key, Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			stop = fakeHost(t, runDir, key, 0)
			return hosts.Started{Exited: make(chan error), Kill: func() {}}, nil
		},
	})

	require.NoError(t, err)
	require.Equal(t, key, ep.Key)
}

func TestAChiefEndpointCreatesTheRunDirectory(t *testing.T) {
	t.Parallel()
	runDir := filepath.Join(t.TempDir(), "run")

	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: hosts.ChiefKey, Socket: "/chief.sock", State: api.HostReady}))

	got, err := hosts.ReadEndpoint(runDir, hosts.ChiefKey)
	require.NoError(t, err)
	require.Equal(t, "/chief.sock", got.Socket)
}
