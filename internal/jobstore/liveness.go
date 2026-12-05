package jobstore

import (
	"os"
	"time"
)

// startSlack absorbs rounding between a stored start time and the one the
// kernel reports: stored times are whole milliseconds, Linux counts in
// clock ticks.
const startSlack = time.Second

// InstanceDead reports whether the Anvil instance instanceID, recorded as
// running in pid since startedAtMs (Unix ms), has exited, as seen from the instance
// selfID. Every process sharing the database runs on this host, so the
// pid says it. A stale heartbeat doesn't: after a laptop sleep every
// heartbeat is stale at once. This process's own pid under another
// instance ID is dead, because /reload-instance replaces the process and
// keeps its pid. A pid whose process started after startedAtMs was reused,
// such as after a reboot, so its instance is dead too; a zero startedAtMs,
// or a platform without process start times, skips that check.
func InstanceDead(instanceID string, pid int, startedAtMs int64, selfID string) bool {
	if pid <= 0 {
		return true
	}
	if pid == os.Getpid() {
		return instanceID != selfID
	}
	if !processAlive(pid) {
		return true
	}
	if started, ok := ProcessStart(pid); ok && startedAtMs > 0 && started.After(time.UnixMilli(startedAtMs).Add(startSlack)) {
		return true
	}
	return false
}
