package jobstore

import "golang.org/x/sys/unix"

// StartToken identifies pid's process among every process that has had
// its pid, and reports false when it can't be read. It's the kernel's
// start time in microseconds, which doesn't move when the clock does.
func StartToken(pid int) (int64, bool) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || info.Proc.P_pid != int32(pid) {
		return 0, false
	}
	tv := info.Proc.P_starttime
	return tv.Sec*1_000_000 + int64(tv.Usec), true
}
