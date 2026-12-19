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
	// The command name is in parentheses and may contain spaces and
	// parentheses of its own, so it runs to the last ')'.
	if _, after, ok := strings.Cut(rest, "("); ok {
		if i := strings.LastIndexByte(after, ')'); i != -1 {
			name = after[:i]
			rest = after[i+1:]
		}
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
