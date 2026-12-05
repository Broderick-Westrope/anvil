package jobstore

import "os"

// InstanceDead reports whether the Anvil instance instanceID, recorded as
// running in pid, has exited, as seen from the instance selfID. Every
// process sharing the database runs on this host, so the pid says it. A
// stale heartbeat doesn't: after a laptop sleep every heartbeat is stale
// at once. This process's own pid under another instance ID is dead,
// because /reload-instance replaces the process and keeps its pid.
func InstanceDead(instanceID string, pid int, selfID string) bool {
	if pid <= 0 {
		return true
	}
	if pid == os.Getpid() {
		return instanceID != selfID
	}
	return !processAlive(pid)
}
