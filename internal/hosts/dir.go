package hosts

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
)

// ErrDirGone is returned by CheckDir when a host's directory no longer
// exists or another directory has taken its path.
var ErrDirGone = errors.New("the directory was removed or replaced")

// DirID returns dir's identity, which changes when dir is removed and
// made again at the same path.
func DirID(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("check directory %s: %w", dir, err)
	}
	return fileID(info), nil
}

// CheckDir fails with ErrDirGone when dir doesn't exist or, when id isn't
// empty, is no longer the directory DirID named id. Any other stat error
// (EIO, ESTALE, EACCES) says nothing about the directory, so it's returned
// without ErrDirGone.
func CheckDir(dir, id string) error {
	now, err := DirID(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: %w", dir, ErrDirGone)
	}
	if err != nil {
		return err
	}
	if id != "" && now != id {
		return fmt.Errorf("%s: %w", dir, ErrDirGone)
	}
	return nil
}

// DirGuard returns a check for a host's directory that fails only once
// CheckDir finds it gone, and then also signals gone; a stat error it can't
// judge passes, so the next check tries again.
func DirGuard(dir, id string) (check func() error, gone <-chan struct{}) {
	signal := make(chan struct{}, 1)
	return func() error {
		err := CheckDir(dir, id)
		if err != nil && !errors.Is(err, ErrDirGone) {
			slog.Warn("Could not check the host directory", "dir", dir, "error", err)
			return nil
		}
		if err != nil {
			select {
			case signal <- struct{}{}:
			default:
			}
		}
		return err
	}, signal
}
