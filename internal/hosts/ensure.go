package hosts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/lock"
)

var (
	// ErrStartTimeout is returned when a started host isn't ready in time.
	// Ensure kills it first, so it can't come up later beside a fallback.
	ErrStartTimeout = errors.New("the host didn't become ready in time")
	// ErrStartFailed is returned when a host exits before it is ready.
	ErrStartFailed = errors.New("the host stopped before it was ready")
	// ErrNoHost is returned by an Ensure that may not start a host when
	// none runs.
	ErrNoHost = errors.New("no host is running")
)

const pollInterval = 25 * time.Millisecond

// drainWait bounds the wait for a restarting or stopping host, whose drain
// alone may take minutes, well past a start's timeout.
const drainWait = 10 * time.Minute

// Started is a host process Ensure started.
type Started struct {
	// Exited receives the process's exit error once it exits.
	Exited <-chan error
	// Kill stops the process.
	Kill func()
}

// EnsureOptions says which host to find and how to start it.
type EnsureOptions struct {
	RunDir string
	Key    string
	// Dir, when set, is the host's directory: Ensure fails with
	// ErrDirGone when it doesn't exist, or isn't the directory a running
	// host started in.
	Dir     string
	Timeout time.Duration
	// Verify, when set, vets a host this call didn't start before Ensure
	// returns it or waits for it, and an error ends Ensure at once. ready
	// is false when the lock is held under the start lock with no ready
	// endpoint, so the holder isn't a host a peer is starting.
	Verify func(ep api.Endpoint, ready bool) error
	// Start starts the host process. Ensure calls it at most once, and
	// only while it holds the start lock for Key. Without it, Ensure only
	// finds a running host.
	Start func() (Started, error)
}

// Ensure returns the endpoint of the ready host for opts.Key, starting
// one when no host holds its lock, or failing with ErrNoHost when
// opts.Start is nil.
func Ensure(ctx context.Context, opts EnsureOptions) (api.Endpoint, error) {
	if opts.Dir != "" {
		if err := CheckDir(opts.Dir, ""); err != nil {
			return api.Endpoint{}, err
		}
	}
	if ep, ok := ready(opts); ok {
		if err := verify(opts, ep, true); err != nil {
			return api.Endpoint{}, err
		}
		return ep, nil
	}
	if ep, ok := waitRestart(ctx, opts); ok {
		if err := verify(opts, ep, true); err != nil {
			return api.Endpoint{}, err
		}
		return ep, nil
	}
	if err := waitStopped(ctx, opts); err != nil {
		return api.Endpoint{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	if err := os.MkdirAll(opts.RunDir, 0o700); err != nil {
		return api.Endpoint{}, fmt.Errorf("create run dir: %w", err)
	}
	release, err := lock.File(ctx, filepath.Join(opts.RunDir, "start-"+opts.Key+".lock"))
	if err != nil {
		return api.Endpoint{}, fmt.Errorf("wait for the host start lock: %w", err)
	}
	defer release()

	if Running(opts.RunDir, opts.Key) {
		ep, ok := ready(opts)
		if err := verify(opts, ep, ok); err != nil {
			return api.Endpoint{}, err
		}
		if ok {
			return ep, nil
		}
		return waitReady(ctx, opts, nil)
	}
	if opts.Start == nil {
		return api.Endpoint{}, ErrNoHost
	}
	started, err := opts.Start()
	if err != nil {
		return api.Endpoint{}, fmt.Errorf("start host: %w", err)
	}
	ep, err := waitReady(ctx, opts, &started)
	if errors.Is(err, ErrStartTimeout) {
		started.Kill()
	}
	return ep, err
}

// waitRestart waits for a host that is restarting in place to be ready
// again, and reports false when none is restarting or it died meanwhile.
// Its lock never drops across the restart, so no other host may start
// until it does.
func waitRestart(ctx context.Context, opts EnsureOptions) (api.Endpoint, bool) {
	ep, err := ReadEndpoint(opts.RunDir, opts.Key)
	if err != nil || ep.State != api.HostRestarting || !Running(opts.RunDir, opts.Key) {
		return api.Endpoint{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, drainWait)
	defer cancel()
	ep, err = waitReady(ctx, opts, nil)
	return ep, err == nil
}

// waitStopped waits for a stopping host to let go of its lock, so the
// host Ensure then starts doesn't time out behind its drain.
func waitStopped(ctx context.Context, opts EnsureOptions) error {
	ep, err := ReadEndpoint(opts.RunDir, opts.Key)
	if err != nil || ep.State != api.HostStopping {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, drainWait)
	defer cancel()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for Running(opts.RunDir, opts.Key) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the stopping host to exit: %w", ctx.Err())
		case <-ticker.C:
		}
	}
	return nil
}

func verify(opts EnsureOptions, ep api.Endpoint, ready bool) error {
	if opts.Dir != "" && ep.DirID != "" {
		if err := CheckDir(opts.Dir, ep.DirID); err != nil {
			return fmt.Errorf("%w since its host started; that host is stopping, so try again in a minute", err)
		}
	}
	if opts.Verify == nil {
		return nil
	}
	return opts.Verify(ep, ready)
}

// waitReady polls until the host for opts.Key is ready. With started, it
// also watches that process for an early exit; without, the host was
// already running and must keep holding its lock.
func waitReady(ctx context.Context, opts EnsureOptions, started *Started) (api.Endpoint, error) {
	var exited <-chan error
	if started != nil {
		exited = started.Exited
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if ep, ok := ready(opts); ok {
			return ep, nil
		}
		if started == nil && !Running(opts.RunDir, opts.Key) {
			return api.Endpoint{}, ErrStartFailed
		}
		select {
		case err := <-exited:
			return api.Endpoint{}, fmt.Errorf("%w: %w", ErrStartFailed, err)
		case <-ctx.Done():
			return api.Endpoint{}, ErrStartTimeout
		case <-ticker.C:
		}
	}
}

// ready returns the endpoint of a host that holds its lock and says it is
// ready.
func ready(opts EnsureOptions) (api.Endpoint, bool) {
	if !Running(opts.RunDir, opts.Key) {
		return api.Endpoint{}, false
	}
	ep, err := ReadEndpoint(opts.RunDir, opts.Key)
	if err != nil || ep.State != api.HostReady {
		return api.Endpoint{}, false
	}
	return ep, true
}
