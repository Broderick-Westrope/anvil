package jobstore

import (
	"time"

	"golang.org/x/sys/unix"
)

// ProcessStart returns when pid's process started, and false when that
// can't be read.
func ProcessStart(pid int) (time.Time, bool) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || info.Proc.P_pid != int32(pid) {
		return time.Time{}, false
	}
	tv := info.Proc.P_starttime
	return time.Unix(tv.Sec, int64(tv.Usec)*int64(time.Microsecond)), true
}
