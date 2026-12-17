package apiserver

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func peerCredentials(c *net.UnixConn) (pid, uid int, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var opErr error
	err = raw.Control(func(fd uintptr) {
		var cred *unix.Ucred
		cred, opErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if opErr == nil {
			pid, uid = int(cred.Pid), int(cred.Uid)
		}
	})
	return pid, uid, errors.Join(err, opErr)
}

// processLineage reports whether pid has a controlling terminal, and its
// ancestors from its parent up to init, from /proc/<pid>/stat.
func processLineage(pid int) (hasTTY bool, ancestors []process, err error) {
	_, ppid, tty, err := procStat(pid)
	if err != nil {
		return false, nil, err
	}
	hasTTY = tty != 0
	for range 64 {
		if ppid <= 1 {
			return hasTTY, ancestors, nil
		}
		name, next, _, err := procStat(ppid)
		if err != nil {
			return false, nil, err
		}
		ancestors = append(ancestors, process{pid: ppid, name: name})
		ppid = next
	}
	return false, nil, errors.New("process ancestry too deep")
}

func procStat(pid int) (name string, ppid, tty int, err error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, 0, err
	}
	// The command name is in parentheses and may contain spaces.
	rest := string(data)
	if open, closing := strings.IndexByte(rest, '('), strings.LastIndexByte(rest, ')'); open >= 0 && closing > open {
		name = rest[open+1 : closing]
		rest = rest[closing+1:]
	}
	fields := strings.Fields(rest)
	if len(fields) < 5 {
		return "", 0, 0, errors.New("short /proc stat")
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, 0, err
	}
	tty, err = strconv.Atoi(fields[4])
	return name, ppid, tty, err
}
