// Package hosts finds and claims Anvil hosts: headless processes that each
// run every session of one working directory. A host proves it exists by
// holding its lock file for life; endpoint files only say how to reach it.
package hosts

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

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

func lockPath(runDir, key string) string {
	return filepath.Join(runDir, "host-"+key+".lock")
}

// Claim takes the host lock for key and returns the func that drops it.
func Claim(runDir, key string) (func(), error) {
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, fmt.Errorf("create run dir: %w", err)
	}
	release, err := lock.TryFile(lockPath(runDir, key))
	if errors.Is(err, lock.ErrContended) {
		return nil, ErrRunning
	}
	return release, err
}

// Running reports whether some process holds the host lock for key.
func Running(runDir, key string) bool {
	release, err := lock.TryFile(lockPath(runDir, key))
	if err != nil {
		return errors.Is(err, lock.ErrContended)
	}
	release()
	return false
}
