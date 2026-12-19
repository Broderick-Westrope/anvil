package jobstore_test

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/stretchr/testify/require"
)

func exitedPid(t *testing.T) int {
	t.Helper()
	name, args := "true", []string{}
	if runtime.GOOS == "windows" {
		name, args = "cmd", []string{"/c", "exit"}
	}
	cmd := exec.CommandContext(t.Context(), name, args...)
	require.NoError(t, cmd.Run())
	return cmd.Process.Pid
}

// parentToken is this process's parent's start token; 0 when unknown.
func parentToken(t *testing.T) int64 {
	t.Helper()
	token, _ := jobstore.StartToken(os.Getppid())
	return token
}

func TestInstanceDead(t *testing.T) {
	t.Parallel()
	self := os.Getpid()

	type liveCase struct {
		instanceID string
		pid        int
		token      int64
		stale      bool
		want       bool
	}
	tests := map[string]liveCase{
		"this process":                         {instanceID: "self", pid: self, want: false},
		"this pid under another instance":      {instanceID: "before-reload", pid: self, want: true},
		"a process that exited":                {instanceID: "other", pid: exitedPid(t), want: true},
		"another process that is still alive":  {instanceID: "other", pid: os.Getppid(), token: parentToken(t), want: false},
		"no start token and a fresh heartbeat": {instanceID: "other", pid: os.Getppid(), want: false},
		"no start token and a stale heartbeat": {instanceID: "legacy", pid: os.Getppid(), stale: true, want: true},
		"a token that matches, asleep":         {instanceID: "other", pid: os.Getppid(), token: parentToken(t), stale: true, want: parentToken(t) == 0},
		"no pid recorded":                      {instanceID: "other", pid: 0, want: true},
	}
	if token := parentToken(t); token != 0 {
		tests["a pid reused by another process"] = liveCase{instanceID: "other", pid: os.Getppid(), token: token + 1, want: true}
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, jobstore.InstanceDead(tt.instanceID, tt.pid, tt.token, tt.stale, "self"))
		})
	}
}

func TestStartTokenIsStable(t *testing.T) {
	t.Parallel()
	first, ok := jobstore.StartToken(os.Getpid())
	if !ok {
		t.Skip("start tokens aren't known on this platform")
	}
	second, _ := jobstore.StartToken(os.Getpid())
	require.Equal(t, first, second)
	require.Equal(t, first, jobstore.SelfStartToken)
	require.NotZero(t, first)
}

func TestInstanceRowDeadFallsBackToTheHeartbeatWithoutAToken(t *testing.T) {
	t.Parallel()
	// Whole milliseconds, as rows store them, so the stale case sits
	// exactly on InstanceLiveWindow.
	now := time.UnixMilli(time.Now().UnixMilli())
	live := db.AnvilInstance{ID: "other", Pid: int64(os.Getppid())}

	fresh := live
	fresh.HeartbeatAt = now.UnixMilli()
	require.False(t, jobstore.InstanceRowDead(fresh, now, "self"))

	stale := live
	stale.HeartbeatAt = now.Add(-jobstore.InstanceLiveWindow).UnixMilli()
	require.True(t, jobstore.InstanceRowDead(stale, now, "self"), "a stale heartbeat with nothing else to go on")
}

func registerParent(t *testing.T, q *db.Queries, tokenDelta int64) int {
	t.Helper()
	parent := os.Getppid()
	token, ok := jobstore.StartToken(parent)
	if !ok {
		t.Skip("no start tokens on this platform")
	}
	now := time.Now().UnixMilli()
	require.NoError(t, q.UpsertAnvilInstance(t.Context(), db.UpsertAnvilInstanceParams{
		ID: "parent", Pid: int64(parent), StartedAt: now, HeartbeatAt: now, StartToken: token + tokenDelta,
	}))
	return parent
}

func TestAProcessTreeWithALiveInstanceInItIsUnderOne(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)
	parent := registerParent(t, q, 0)

	require.True(t, jobstore.UnderLiveInstance(t.Context(), q, []int{os.Getpid(), parent}))
	require.False(t, jobstore.UnderLiveInstance(t.Context(), q, []int{os.Getpid()}))
}

func TestAnInstanceWhosePidWasReusedIsntLive(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)
	parent := registerParent(t, q, 1)

	require.False(t, jobstore.UnderLiveInstance(t.Context(), q, []int{os.Getpid(), parent}))
}

func TestAProcessTreeWithAnAddedPidInItIsUnderAnInstance(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)

	require.True(t, jobstore.UnderLiveInstance(t.Context(), q, []int{os.Getpid(), 4242}, 4242))
}

func TestAnUnreadableInstanceListCountsAsUnderAnInstance(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.True(t, jobstore.UnderLiveInstance(ctx, q, []int{os.Getpid()}))
}
