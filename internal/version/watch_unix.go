//go:build !windows

package version

import "golang.org/x/sys/unix"

// changeTime is path's inode change time in nanoseconds, 0 when unknown.
func changeTime(path string) int64 {
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		return 0
	}
	return st.Ctim.Nano()
}
