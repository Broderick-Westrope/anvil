package cmd

import "os/exec"

// detach does nothing: Windows has no hosts yet.
func detach(*exec.Cmd) {}
