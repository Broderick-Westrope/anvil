package hosts_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/lock"
	"github.com/stretchr/testify/require"
)

func TestAnEndpointReadsBackAsWritten(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	ep := api.Endpoint{PID: 42, Key: "k1", Socket: "/s", WorkingDir: "/repo", State: api.HostReady}

	require.NoError(t, hosts.WriteEndpoint(runDir, ep))

	got, err := hosts.ReadEndpoint(runDir, "k1")
	require.NoError(t, err)
	require.Equal(t, ep, got)
}

// fakeHost claims key's host lock and turns ready after readyAfter, or
// before it returns when readyAfter is 0, so a short start timeout can't
// race the goroutine that marks it ready.
func fakeHost(t *testing.T, runDir, key string, readyAfter time.Duration) func() {
	t.Helper()
	release, err := hosts.Claim(runDir, key)
	require.NoError(t, err)
	if readyAfter == 0 {
		require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: key, Socket: "/sock", State: api.HostReady}))
		return sync.OnceFunc(release.Release)
	}
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: key, State: api.HostStarting}))
	done := make(chan struct{})
	go func() {
		select {
		case <-time.After(readyAfter):
			_ = hosts.WriteEndpoint(runDir, api.Endpoint{Key: key, Socket: "/sock", State: api.HostReady})
		case <-done:
		}
	}()
	return sync.OnceFunc(func() { close(done); release.Release() })
}

func TestEnsureReturnsARunningReadyHostWithoutStarting(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	stop := fakeHost(t, runDir, "k", 0)
	defer stop()

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			t.Error("Ensure started a host when one was running")
			return hosts.Started{}, errors.New("unexpected start")
		},
	})
	require.NoError(t, err)
	require.Equal(t, "/sock", ep.Socket)
}

func TestEnsureStartsAHostAndWaitsUntilItIsReady(t *testing.T) {
	t.Parallel()
	runDir := filepath.Join(t.TempDir(), "run")
	var stops []func()
	defer func() {
		for _, stop := range stops {
			stop()
		}
	}()

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			stops = append(stops, fakeHost(t, runDir, "k", 50*time.Millisecond))
			return hosts.Started{Exited: make(chan error), Kill: func() {}}, nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, api.HostReady, ep.State)
}

func TestConcurrentEnsuresStartOneHost(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	var starts atomic.Int32
	var mu sync.Mutex
	var stops []func()
	defer func() {
		for _, stop := range stops {
			stop()
		}
	}()
	opts := hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			starts.Add(1)
			mu.Lock()
			stops = append(stops, fakeHost(t, runDir, "k", 20*time.Millisecond))
			mu.Unlock()
			return hosts.Started{Exited: make(chan error), Kill: func() {}}, nil
		},
	}

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_, err := hosts.Ensure(context.Background(), opts)
			require.NoError(t, err)
		})
	}
	wg.Wait()
	require.Equal(t, int32(1), starts.Load())
}

func TestEnsureKillsAHostThatIsNotReadyInTime(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	var killed atomic.Bool

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 100 * time.Millisecond,
		Start: func() (hosts.Started, error) {
			exited := make(chan error, 1)
			return hosts.Started{Exited: exited, Kill: func() {
				killed.Store(true)
				exited <- errors.New("signal: killed")
			}}, nil
		},
	})
	require.ErrorIs(t, err, hosts.ErrStartTimeout)
	require.True(t, killed.Load())
}

func TestEnsureCancelledWhileStartingKillsAndReapsTheHostItStarted(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	var reaped atomic.Bool

	_, err := hosts.Ensure(ctx, hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: time.Minute,
		Start: func() (hosts.Started, error) {
			cancel()
			exited := make(chan error)
			return hosts.Started{Exited: exited, Kill: func() {
				go func() {
					time.Sleep(50 * time.Millisecond)
					reaped.Store(true)
					exited <- errors.New("signal: killed")
				}()
			}}, nil
		},
	})

	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, hosts.ErrStartTimeout)
	require.True(t, reaped.Load(), "Ensure returns once the killed host has exited")
}

func TestEnsureReportsAHostThatExitsBeforeItIsReady(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	crash := errors.New("exit status 2")

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			exited := make(chan error, 1)
			exited <- crash
			return hosts.Started{Exited: exited, Kill: func() {}}, nil
		},
	})
	require.ErrorIs(t, err, hosts.ErrStartFailed)
	require.ErrorIs(t, err, crash)
}

func TestEnsureWithoutAStarterFindsARunningHost(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	stop := fakeHost(t, runDir, "k", 50*time.Millisecond)
	defer stop()

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{RunDir: runDir, Key: "k", Timeout: 2 * time.Second})

	require.NoError(t, err)
	require.Equal(t, api.HostReady, ep.State)
}

func TestEnsureWithoutAStarterAndNoHostFails(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{RunDir: runDir, Key: "k", Timeout: 2 * time.Second})

	require.ErrorIs(t, err, hosts.ErrNoHost)
	require.False(t, hosts.Running(runDir, "k"))
}

func TestEnsureRefusesADirectoryThatIsGone(t *testing.T) {
	t.Parallel()
	gone := filepath.Join(t.TempDir(), "wt")

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: t.TempDir(), Key: "k", Dir: gone, Timeout: time.Second,
		Start: func() (hosts.Started, error) {
			t.Error("Ensure started a host for a gone directory")
			return hosts.Started{}, errors.New("unexpected start")
		},
	})

	require.ErrorIs(t, err, hosts.ErrDirGone)
	require.ErrorContains(t, err, gone)
}

func TestEnsureRefusesAHostWhoseDirectoryWasReplaced(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	dir := t.TempDir()
	release, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	defer release.Release()
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", Socket: "/sock", State: api.HostReady, DirID: "1:2"}))

	_, err = hosts.Ensure(context.Background(), hosts.EnsureOptions{RunDir: runDir, Key: "k", Dir: dir, Timeout: time.Second})

	require.ErrorIs(t, err, hosts.ErrDirGone)
	require.ErrorContains(t, err, "stopping")
}

func TestEnsureAttachesToAHostOfTheSameDirectory(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	dir := t.TempDir()
	id, err := hosts.DirID(dir)
	require.NoError(t, err)
	release, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	defer release.Release()
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", Socket: "/sock", State: api.HostReady, DirID: id}))

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{RunDir: runDir, Key: "k", Dir: dir, Timeout: time.Second})

	require.NoError(t, err)
	require.Equal(t, "/sock", ep.Socket)
}

func TestEnsureWaitsOutARestartLongerThanItsStartTimeout(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	t.Cleanup(held.Release)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", State: api.HostRestarting}))
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", Socket: "/sock", State: api.HostReady})
	}()

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 50 * time.Millisecond,
		Start: func() (hosts.Started, error) {
			t.Error("Ensure started a second host during a restart")
			return hosts.Started{}, errors.New("unexpected start")
		},
	})

	require.NoError(t, err)
	require.Equal(t, "/sock", ep.Socket)
}

func TestEnsureStartsAHostWhenARestartingOneDies(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", State: api.HostRestarting}))
	go func() {
		time.Sleep(100 * time.Millisecond)
		held.Release()
	}()
	var stops []func()
	defer func() {
		for _, stop := range stops {
			stop()
		}
	}()

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			stops = append(stops, fakeHost(t, runDir, "k", 0))
			return hosts.Started{Exited: make(chan error), Kill: func() {}}, nil
		},
	})

	require.NoError(t, err)
	require.Equal(t, "/sock", ep.Socket)
}

func TestEnsureStartsAHostOnceAStoppingOneLetsGoPastItsStartTimeout(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", Socket: "/old", State: api.HostStopping}))
	go func() {
		time.Sleep(300 * time.Millisecond)
		hosts.RemoveEndpoint(runDir, "k")
		held.Release()
	}()
	var stops []func()
	defer func() {
		for _, stop := range stops {
			stop()
		}
	}()

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			require.False(t, hosts.Running(runDir, "k"), "the stopping host has let go before a new one starts")
			stops = append(stops, fakeHost(t, runDir, "k", 0))
			return hosts.Started{Exited: make(chan error), Kill: func() {}}, nil
		},
	})

	require.NoError(t, err)
	require.Equal(t, "/sock", ep.Socket)
}

func TestEnsureWaitsForAStoppingHostLongerThanItsStartTimeout(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", State: api.HostStopping}))
	go func() {
		time.Sleep(300 * time.Millisecond)
		held.Release()
	}()
	var stops []func()
	defer func() {
		for _, stop := range stops {
			stop()
		}
	}()

	_, err = hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 100 * time.Millisecond,
		Start: func() (hosts.Started, error) {
			stops = append(stops, fakeHost(t, runDir, "k", 0))
			return hosts.Started{Exited: make(chan error), Kill: func() {}}, nil
		},
	})

	require.NoError(t, err)
}

func TestEnsureRefusesAHostThatBecomesReadyInAReplacedDirectory(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	dir := t.TempDir()
	held, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	t.Cleanup(held.Release)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", State: api.HostStarting}))
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", Socket: "/sock", State: api.HostReady, DirID: "1:2"})
	}()

	_, err = hosts.Ensure(context.Background(), hosts.EnsureOptions{RunDir: runDir, Key: "k", Dir: dir, Timeout: 2 * time.Second})

	require.ErrorIs(t, err, hosts.ErrDirGone)
}

func TestEnsureWaitingTooLongBehindAPeersStartTimesOut(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	release, err := lock.File(t.Context(), filepath.Join(runDir, "start-k.lock"))
	require.NoError(t, err)
	t.Cleanup(release)

	_, err = hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 50 * time.Millisecond,
		Start: func() (hosts.Started, error) {
			t.Error("Ensure started a host without the start lock")
			return hosts.Started{}, errors.New("unexpected start")
		},
	})

	require.ErrorIs(t, err, hosts.ErrStartTimeout)
}

func TestEnsureTellsAHostItStartedThatItIsReady(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	var stops []func()
	defer func() {
		for _, stop := range stops {
			stop()
		}
	}()
	var ready atomic.Bool

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: runDir, Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			stops = append(stops, fakeHost(t, runDir, "k", 0))
			return hosts.Started{Exited: make(chan error), Kill: func() {}, Ready: func() { ready.Store(true) }}, nil
		},
	})

	require.NoError(t, err)
	require.True(t, ready.Load())
}

func TestEnsureDoesntCallAHostThatExitedFirstReady(t *testing.T) {
	t.Parallel()
	exited := make(chan error, 1)
	exited <- nil

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{
		RunDir: t.TempDir(), Key: "k", Timeout: 2 * time.Second,
		Start: func() (hosts.Started, error) {
			return hosts.Started{Exited: exited, Kill: func() {}, Ready: func() { t.Error("a host that exited isn't ready") }}, nil
		},
	})

	require.ErrorIs(t, err, hosts.ErrStartFailed)
}

func TestEnsureWaitsForAStartingHostOnlyItsStartTimeout(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	held, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	t.Cleanup(held.Release)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", State: api.HostStarting}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	_, err = hosts.Ensure(ctx, hosts.EnsureOptions{RunDir: runDir, Key: "k", Timeout: 100 * time.Millisecond})

	require.ErrorIs(t, err, hosts.ErrStartTimeout, "only a restarting host is waited on past the start timeout")
}

func TestEnsureWithoutADirectoryAttachesToAHostOfOne(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	release, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	defer release.Release()
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", Socket: "/sock", State: api.HostReady, DirID: "1:2"}))

	ep, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{RunDir: runDir, Key: "k", Timeout: time.Second})

	require.NoError(t, err)
	require.Equal(t, "/sock", ep.Socket)
}

func TestEnsureReportsAStartLockItCannotOpen(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(runDir, "start-k.lock"), 0o700))

	_, err := hosts.Ensure(context.Background(), hosts.EnsureOptions{RunDir: runDir, Key: "k", Timeout: time.Second})

	require.ErrorContains(t, err, "open lock file")
}
