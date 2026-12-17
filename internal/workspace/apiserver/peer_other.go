//go:build !darwin && !linux

package apiserver

import (
	"errors"
	"net"
)

var errNoPeerCredentials = errors.New("peer credentials aren't supported on this platform")

func peerCredentials(*net.UnixConn) (pid, uid int, err error) {
	return 0, 0, errNoPeerCredentials
}

func processLineage(int) (bool, []process, error) {
	return false, nil, errNoPeerCredentials
}
