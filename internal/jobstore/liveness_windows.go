//go:build windows

package jobstore

import "os"

// processAlive reports whether pid is running. On Windows, FindProcess
// opens the process and fails when there is none.
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = p.Release()
	return true
}
