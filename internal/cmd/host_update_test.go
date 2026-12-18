package cmd

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/stretchr/testify/require"
)

// installedOver writes a first build to an executable, returns its path
// and build ID, then installs a second build over it.
func installedOver(t *testing.T) (exe, running string) {
	t.Helper()
	exe = filepath.Join(t.TempDir(), "anvil")
	require.NoError(t, os.WriteFile(exe, []byte("build one"), 0o755))
	running, err := version.FileBuildID(exe)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(exe, []byte("build two"), 0o755))
	return exe, running
}

// pollTwice runs the watch through two polls a minute apart, long after
// any client input.
func pollTwice(t *testing.T, run func(ctx context.Context, polls <-chan time.Time)) {
	t.Helper()
	polls := make(chan time.Time)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		run(ctx, polls)
		close(done)
	}()
	start := time.Now()
	polls <- start
	polls <- start.Add(time.Minute)
	cancel()
	<-done
}

func TestAQuietHostRestartsOntoABuildInstalledOverItsExecutable(t *testing.T) {
	t.Parallel()
	exe, running := installedOver(t)
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	r.executable = func() (string, error) { return exe, nil }

	pollTwice(t, func(ctx context.Context, polls <-chan time.Time) {
		w := hostUpdateWatch(exe, running, r, func() bool { return false }, func(string) {}, func(string, string) {}, func() time.Time { return time.Time{} })
		w.Polls = polls
		w.Run(ctx)
	})

	require.Equal(t, exe, waitReady(t, r))
}

func TestAHostAlreadyRestartingOnlySaysTheUpdateIsReady(t *testing.T) {
	t.Parallel()
	exe, running := installedOver(t)
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	r.running.Store(true)
	var mu sync.Mutex
	var readies []string

	pollTwice(t, func(ctx context.Context, polls <-chan time.Time) {
		w := hostUpdateWatch(exe, running, r, func() bool { return false }, func(id string) {
			mu.Lock()
			defer mu.Unlock()
			readies = append(readies, id)
		}, func(string, string) {}, func() time.Time { return time.Time{} })
		w.Polls = polls
		w.Run(ctx)
	})

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, readies, 1)
	require.Zero(t, f.preflights)
}

func TestAHostWithWorkOnlySaysTheUpdateIsReady(t *testing.T) {
	t.Parallel()
	exe, running := installedOver(t)
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	var readies int

	pollTwice(t, func(ctx context.Context, polls <-chan time.Time) {
		w := hostUpdateWatch(exe, running, r, func() bool { return true }, func(string) { readies++ }, func(string, string) {}, func() time.Time { return time.Time{} })
		w.Polls = polls
		w.Run(ctx)
	})

	require.Equal(t, 1, readies)
	require.Zero(t, f.preflights)
}
