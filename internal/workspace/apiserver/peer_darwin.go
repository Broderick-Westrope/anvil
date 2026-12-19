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
