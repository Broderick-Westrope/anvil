// Package lineage reads a process's ancestry from the operating system.
package lineage

import "errors"

type Process struct {
	PID  int
	Name string
}

const maxDepth = 64

// Read reports whether pid has a controlling terminal, and its ancestors
// from its parent up to init or launchd.
func Read(pid int) (hasTTY bool, ancestors []Process, err error) {
	_, ppid, hasTTY, err := stat(pid)
	if err != nil {
		return false, nil, err
	}
	for range maxDepth {
		if ppid <= 1 {
			return hasTTY, ancestors, nil
		}
		name, next, _, err := stat(ppid)
		if err != nil {
			return false, nil, err
		}
		ancestors = append(ancestors, Process{PID: ppid, Name: name})
		ppid = next
	}
	return false, nil, errors.New("process ancestry too deep")
}

// Ancestors returns pid's ancestor processes, parent first, or nil when
// they can't be read.
func Ancestors(pid int) []int {
	_, ancestors, err := Read(pid)
	if err != nil {
		return nil
	}
	var out []int
	for _, a := range ancestors {
		out = append(out, a.PID)
	}
	return out
}

// Executable returns pid's executable path as the kernel resolved it when
// the process started, not the path it was started by, so a symlink
// can't pose as another program. It fails where it can't read one: off
// macOS, and in builds without cgo.
func Executable(pid int) (string, error) {
	return executable(pid)
}
