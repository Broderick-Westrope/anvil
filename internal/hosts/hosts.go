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

// ChiefKey is the key of the chief host. The chief lease is global, so
// there is one chief host whatever its executable or directory.
const ChiefKey = "chief"

// ErrRunning is returned by Claim when another process holds the host lock.
var ErrRunning = errors.New("a host with this key is already running")

// Key names the plain host for dir started from executable against dataDir.
func Key(executable, dataDir, dir string) string {
	sum := sha256.Sum256([]byte(executable + "\x00" + dataDir + "\x00" + dir))
	return hex.EncodeToString(sum[:8])
}

// ChiefLock is the chief lease in the global data dir. It is the chief
// host's host lock, so an old standalone chief and a chief host exclude
// each other.
func ChiefLock(dataDir string) string {
	return filepath.Join(dataDir, "locks", "chief.lock")
}

// lockPath is the host lock for key: the chief lease for the chief host,
// whose run dir sits in the same global data dir.
func lockPath(runDir, key string) string {
	if key == ChiefKey {
		return ChiefLock(filepath.Dir(runDir))
	}
	return filepath.Join(runDir, "host-"+key+".lock")
}

// probeWait is how long Claim waits out a lock held by someone else, which
// outlasts a Running probe but not a host.
const probeWait = 300 * time.Millisecond

// Claim takes the host lock for key.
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

// Adopt takes over the host lock for key that a restarting host passed
// across its exec as fd.
func Adopt(runDir, key string, fd int) (*lock.Held, error) {
	return lock.Adopt(uintptr(fd), lockPath(runDir, key))
}

// Running reports whether some process holds the host lock for key. It
// takes the lock for a moment to find out, which Claim waits out.
func Running(runDir, key string) bool {
	return held(lockPath(runDir, key))
}

func held(path string) bool {
	release, err := lock.TryFile(path)
	if err != nil {
		return errors.Is(err, lock.ErrContended)
	}
	release()
	return false
}
