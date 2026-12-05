package jobstore

import "os"

// InstanceDead reports whether the Anvil instance instanceID, recorded as
// running in pid with start token token (StartToken; 0 when unknown), has
// exited, as seen from the instance selfID. Every process sharing the
// database runs on this host, so the pid says it. A stale heartbeat
// doesn't: after a laptop sleep every heartbeat is stale at once. This
// process's own pid under another instance ID is dead, because
// /reload-instance replaces the process and keeps its pid. A pid whose
// process has another start token was reused, such as after a reboot.
func InstanceDead(instanceID string, pid int, token int64, selfID string) bool {
	if pid <= 0 {
		return true
	}
	if pid == os.Getpid() {
		return instanceID != selfID
	}
	if !processAlive(pid) {
		return true
	}
	current, ok := StartToken(pid)
	return ok && token != 0 && current != token
}

// SelfStartToken is this process's start token, or 0 when unknown.
var SelfStartToken = func() int64 {
	token, _ := StartToken(os.Getpid())
	return token
}()
