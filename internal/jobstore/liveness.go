package jobstore

import (
	"context"
	"os"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
)

// HeartbeatUnknown is InstanceDead's heartbeatStale for callers with no
// heartbeat to go on, such as a background task call's row.
const HeartbeatUnknown = false

// InstanceRowDead applies InstanceDead to an anvil_instances row, judging
// its heartbeat stale at now by InstanceLiveWindow.
func InstanceRowDead(inst db.AnvilInstance, now time.Time, selfID string) bool {
	stale := now.Sub(time.UnixMilli(inst.HeartbeatAt)) >= InstanceLiveWindow
	return InstanceDead(inst.ID, int(inst.Pid), inst.StartToken, stale, selfID)
}

// LivePIDs returns the processes of the registered Anvil instances that
// are still alive.
func LivePIDs(ctx context.Context, q db.Querier) (map[int]bool, error) {
	instances, err := q.ListAnvilInstances(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	pids := map[int]bool{}
	for _, in := range instances {
		if !InstanceRowDead(in, now, "") {
			pids[int(in.Pid)] = true
		}
	}
	return pids, nil
}

// UnderLiveInstance reports whether any of tree, a process and its
// ancestors, is the process of a live Anvil instance or one of also. It
// fails closed: an unreadable instance list counts as one.
func UnderLiveInstance(ctx context.Context, q db.Querier, tree []int, also ...int) bool {
	live, err := LivePIDs(ctx, q)
	if err != nil {
		return true
	}
	for _, pid := range also {
		live[pid] = true
	}
	for _, pid := range tree {
		if live[pid] {
			return true
		}
	}
	return false
}

// InstanceDead reports whether the Anvil instance instanceID, recorded as
// running in pid with start token token (StartToken; 0 when unknown), has
// exited, as seen from the instance selfID. Every process sharing the
// database runs on this host, so the pid says it; a stale heartbeat alone
// doesn't, since after a laptop sleep every heartbeat is stale at once.
// This process's own pid under another instance ID is dead, because
// /reload-instance replaces the process and keeps its pid. A pid whose
// process has another start token was reused, such as after a reboot.
// Without a token to compare (rows written without one, or platforms
// without StartToken, such as Windows), a running pid counts as the
// instance only while heartbeatStale is false, so a reused pid can't keep
// a dead instance alive for good. Pass false when the heartbeat isn't
// known.
func InstanceDead(instanceID string, pid int, token int64, heartbeatStale bool, selfID string) bool {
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
	if !ok || token == 0 {
		return heartbeatStale
	}
	return current != token
}

// SelfStartToken is this process's start token, or 0 when unknown.
var SelfStartToken = func() int64 {
	token, _ := StartToken(os.Getpid())
	return token
}()
