//go:build !windows

package cmd

import (
	"os/exec"
	"syscall"
)

// detach starts c in its own session, so closing the client's terminal
// doesn't signal the host.
func detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
