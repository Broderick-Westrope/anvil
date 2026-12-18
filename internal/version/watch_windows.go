//go:build windows

package version

// changeTime is 0: Windows has no inode change time, so the other fields
// decide.
func changeTime(string) int64 { return 0 }
