//go:build !darwin && !linux

package jobstore

import "time"

// ProcessStart reports false: this platform's process start times aren't
// read, so pid reuse goes undetected.
func ProcessStart(int) (time.Time, bool) {
	return time.Time{}, false
}
