package apiserver

import (
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

func peerCredentials(c *net.UnixConn) (pid, uid int, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var opErr error
	err = raw.Control(func(fd uintptr) {
		pid, opErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		if opErr != nil {
			return
		}
		var cred *unix.Xucred
		cred, opErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if opErr == nil {
			uid = int(cred.Uid)
		}
	})
	return pid, uid, errors.Join(err, opErr)
}

// processLineage reports whether pid has a controlling terminal, and its
// ancestors from its parent up to launchd.
func processLineage(pid int) (hasTTY bool, ancestors []process, err error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return false, nil, err
	}
	hasTTY = info.Eproc.Tdev != -1 && info.Eproc.Tdev != 0
	ppid := int(info.Eproc.Ppid)
	for range 64 {
		if ppid <= 1 {
			return hasTTY, ancestors, nil
		}
		parent, err := unix.SysctlKinfoProc("kern.proc.pid", ppid)
		if err != nil {
			return false, nil, err
		}
		ancestors = append(ancestors, process{pid: ppid, name: unix.ByteSliceToString(parent.Proc.P_comm[:])})
		ppid = int(parent.Eproc.Ppid)
	}
	return false, nil, errors.New("process ancestry too deep")
}
