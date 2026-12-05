package jobstore

import (
	"bytes"
	"os"
	"strconv"
	"strings"
)

// StartToken identifies pid's process among every process that has had
// its pid, and reports false when it can't be read. It's the start time
// in clock ticks since boot from /proc/<pid>/stat, combined with the boot
// ID, so it neither moves with clock steps nor repeats across reboots.
func StartToken(pid int) (int64, bool) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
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
	return ticks ^ bootSalt, true
}

// bootSalt mixes the boot ID into start tokens, so a tick count from an
// earlier boot doesn't match.
var bootSalt = func() int64 {
	id, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return 0
	}
	var h int64
	for _, b := range bytes.TrimSpace(id) {
		h = h*31 + int64(b)
	}
	// Keep it positive and clear of the low bits ticks use.
	return (h & 0x7fffffff) << 32
}()
