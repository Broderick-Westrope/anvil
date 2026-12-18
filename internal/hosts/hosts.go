// Package hosts finds and claims Anvil hosts: headless processes that each
// run every session of one working directory. A host proves it exists by
// holding its lock file for life; endpoint files only say how to reach it.
package hosts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/lock"
)

const ChiefKey = "chief"

// ErrRunning is returned by Claim when another process holds the host lock.
var ErrRunning = errors.New("a host with this key is already running")

func Key(executable, dataDir, dir string) string {
	sum := sha256.Sum256([]byte(executable + "\x00" + dataDir + "\x00" + dir))
	return hex.EncodeToString(sum[:8])
}

func ChiefLock(dataDir string) string {
	return filepath.Join(dataDir, "locks", "chief.lock")
}

func lockPath(runDir, key string) string {
	if key == ChiefKey {
		return ChiefLock(filepath.Dir(runDir))
	}
	return filepath.Join(runDir, "host-"+key+".lock")
}

const probeWait = 300 * time.Millisecond

func Claim(runDir, key string) (*lock.Held, error) {
	path := lockPath(runDir, key)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeWait)
	defer cancel()
	held, err := lock.Hold(ctx, path)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, ErrRunning
	}
	return held, err
}

func Adopt(runDir, key string, fd int) (*lock.Held, error) {
	return lock.Adopt(uintptr(fd), lockPath(runDir, key))
}

// Running reports whether some process holds the host lock for key. It
// takes a shared lock for a moment to find out, which Claim waits out.
func Running(runDir, key string) bool {
	return held(lockPath(runDir, key))
}

func held(path string) bool {
	release, err := lock.TryShared(path)
	if err != nil {
		return errors.Is(err, lock.ErrContended)
	}
	release()
	return false
}
