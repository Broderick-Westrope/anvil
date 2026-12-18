package hosts

import (
	"errors"
	"fmt"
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

// CheckDir fails with ErrDirGone unless dir exists and, when id isn't
// empty, is still the directory DirID named id.
func CheckDir(dir, id string) error {
	now, err := DirID(dir)
	if err != nil {
		return fmt.Errorf("%s: %w", dir, ErrDirGone)
	}
	if id != "" && now != id {
		return fmt.Errorf("%s: %w", dir, ErrDirGone)
	}
	return nil
}
