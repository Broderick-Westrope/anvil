package lineage

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

func stat(pid int) (name string, ppid int, hasTTY bool, err error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, false, err
	}
	return parseStat(string(data))
}

// parseStat reads the command name, parent pid and controlling terminal
// from a /proc/<pid>/stat line.
func parseStat(rest string) (name string, ppid int, hasTTY bool, err error) {
	// The command name is in parentheses and may contain spaces.
	if open, closing := strings.IndexByte(rest, '('), strings.LastIndexByte(rest, ')'); open >= 0 && closing > open {
		name = rest[open+1 : closing]
		rest = rest[closing+1:]
	}
	fields := strings.Fields(rest)
	if len(fields) < 5 {
		return "", 0, false, errors.New("short /proc stat")
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, false, err
	}
	tty, err := strconv.Atoi(fields[4])
	return name, ppid, tty != 0, err
}
