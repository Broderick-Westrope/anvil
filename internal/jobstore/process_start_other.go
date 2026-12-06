//go:build !darwin && !linux

package jobstore

// StartToken reports false: this platform's process start times aren't
// read, so pid reuse goes undetected.
func StartToken(int) (int64, bool) {
	return 0, false
}
