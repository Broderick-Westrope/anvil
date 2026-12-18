//go:build !windows

package apiserver

import (
	"os"
	"syscall"
)

// fileOwner returns the uid that owns the file info describes.
func fileOwner(info os.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
