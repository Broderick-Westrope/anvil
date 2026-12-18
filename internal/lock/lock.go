// Package lock provides cross-process advisory file locking.
//
// File acquires an exclusive lock on the file at path, blocking until
// the context is cancelled (or its deadline elapses). TryFile does the
// same but returns ErrContended immediately if the lock is already
// held. In both cases the returned release function drops the lock and
// closes the underlying file descriptor.
//
// The lock is released automatically by the kernel on process
// termination (including crash), so no stale-lock recovery is needed.
//
// The lock file at path is created if it does not exist. It is never
// unlinked — flock is keyed by inode, not path, and unlinking could
// create a window where two processes lock different inodes at the
// same path.
//
// This is the canonical file-locking helper for Anvil. Callers should
// prefer it over rolling their own platform-specific code.
package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
)

// ErrContended is returned by TryFile when the lock is already held by
// another process.
var ErrContended = errors.New("file lock is held by another process")

// File acquires an exclusive advisory lock on the file at path, blocking
// until the lock is acquired or ctx is cancelled. It returns a release
// function that drops the lock and closes the underlying file descriptor.
//
// Pass a context with a deadline (e.g. context.WithTimeout) to bound the
// wait. Pass context.Background() to block indefinitely.
func File(ctx context.Context, path string) (func(), error) {
	h, err := Hold(ctx, path)
	if err != nil {
		return nil, err
	}
	return h.Release, nil
}

// TryFile is like File but returns ErrContended immediately if the lock
// is already held by another process. Use this when you want to fail
// fast rather than wait.
func TryFile(path string) (func(), error) {
	h, err := TryHold(path)
	if err != nil {
		return nil, err
	}
	return h.Release, nil
}

type Held struct {
	f       *os.File
	release func()
	passed  atomic.Bool
}

func Hold(ctx context.Context, path string) (*Held, error) {
	return hold(path, func(f *os.File) (func(), error) { return lockFile(ctx, f) })
}

func TryHold(path string) (*Held, error) {
	return hold(path, func(f *os.File) (func(), error) { return tryLockFile(f, true) })
}

// TryShared takes a shared lock on path, failing with ErrContended only
// while another process holds it exclusively, so concurrent probes don't
// see each other as a holder.
func TryShared(path string) (func(), error) {
	h, err := hold(path, func(f *os.File) (func(), error) { return tryLockFile(f, false) })
	if err != nil {
		return nil, err
	}
	return h.Release, nil
}

func hold(path string, take func(f *os.File) (func(), error)) (*Held, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file %q: %w", path, err)
	}
	release, err := take(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &Held{f: f, release: release}, nil
}

// Release drops the lock and closes its descriptor, unless the lock was
// passed: the process this one execs holds it then, and an unlock here
// would drop it there too, since both share the open file.
func (h *Held) Release() {
	if h.passed.Load() {
		return
	}
	h.release()
	h.f.Close()
}

func (h *Held) Fd() uintptr {
	return h.f.Fd()
}

// Pass readies the lock for the process this one is about to exec: its
// descriptor, returned, stays open across the exec, and Release no
// longer unlocks it. Call it last before the exec, so no child started
// meanwhile inherits the lock.
func (h *Held) Pass() (uintptr, error) {
	fd := h.f.Fd()
	if err := keepOnExec(fd); err != nil {
		return 0, fmt.Errorf("pass lock %s: %w", h.f.Name(), err)
	}
	h.passed.Store(true)
	return fd, nil
}

// Adopt takes over the lock on path that the process which exec'd this
// one passed as fd. It checks fd is open on path's file and holds its
// lock, then makes it close-on-exec again so no child inherits it. A
// descriptor open on some other file is left alone.
func Adopt(fd uintptr, path string) (*Held, error) {
	f, release, err := adoptFile(fd, path)
	if err != nil {
		return nil, fmt.Errorf("adopt lock %s: %w", path, err)
	}
	return &Held{f: f, release: release}, nil
}
