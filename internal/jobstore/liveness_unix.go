//go:build !windows

package jobstore

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid is running. A process another user
// owns can't be signalled but is alive.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
