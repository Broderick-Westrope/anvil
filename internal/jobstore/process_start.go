package jobstore

import (
	"bytes"
	"strconv"
	"strings"
)

// startTicks reads the start time, in clock ticks since boot, from the
// contents of a Linux /proc/<pid>/stat file.
func startTicks(stat []byte) (int64, bool) {
	// The command name can hold spaces and parentheses; fields resume
	// after its last ')'.
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, false
	}
	fields := strings.Fields(string(stat[end+1:]))
	// starttime is field 22 overall, the 20th after the command name.
	if len(fields) < 20 {
		return 0, false
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return ticks, true
}

// saltOf hashes a boot ID into the high bits of a start token, clear of
// the low bits start ticks use, and positive.
func saltOf(bootID []byte) int64 {
	var h int64
	for _, b := range bytes.TrimSpace(bootID) {
		h = h*31 + int64(b)
	}
	return (h & 0x7fffffff) << 32
}
