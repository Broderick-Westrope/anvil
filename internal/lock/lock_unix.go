//go:build !windows

package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// retrySleep is the interval between non-blocking flock retries in the
// blocking File path. Small enough that contention resolution feels
// snappy; large enough that we don't burn a CPU spinning.
const retrySleep = 100 * time.Millisecond

func lockFile(ctx context.Context, f *os.File) (func(), error) {
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN) }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("flock: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("acquire lock: %w", ctx.Err())
		case <-time.After(retrySleep):
		}
	}
}

func tryLockFile(f *os.File, exclusive bool) (func(), error) {
	how := unix.LOCK_SH
	if exclusive {
		how = unix.LOCK_EX
	}
	if err := unix.Flock(int(f.Fd()), how|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrContended
		}
		return nil, fmt.Errorf("flock: %w", err)
	}
	return func() { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN) }, nil
}

func keepOnExec(fd uintptr) error {
	flags, err := unix.FcntlInt(fd, unix.F_GETFD, 0)
	if err != nil {
		return fmt.Errorf("read descriptor flags: %w", err)
	}
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, flags&^unix.FD_CLOEXEC); err != nil {
		return fmt.Errorf("clear close-on-exec: %w", err)
	}
	return nil
}

// adoptFile checks fd, inherited across an exec, is open on path's file
// and still holds its lock, and makes it close-on-exec again. Locking a
// file this open file already locks succeeds; one it doesn't is refused
// like any held lock. The descriptor becomes an *os.File only once it's
// known to be the lock, since closing that file closes the descriptor.
func adoptFile(fd uintptr, path string) (*os.File, func(), error) {
	var opened, want unix.Stat_t
	if err := unix.Fstat(int(fd), &opened); err != nil {
		return nil, nil, fmt.Errorf("descriptor %d: %w", fd, err)
	}
	if err := unix.Stat(path, &want); err != nil {
		return nil, nil, fmt.Errorf("stat: %w", err)
	}
	if opened.Dev != want.Dev || opened.Ino != want.Ino {
		return nil, nil, fmt.Errorf("descriptor %d isn't that file", fd)
	}
	f := os.NewFile(fd, path)
	release, err := tryLockFile(f, true)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	unix.CloseOnExec(int(fd))
	return f, release, nil
}
