package jobstore_test

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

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

// parentStart is when this process's parent started, in Unix ms, truncated
// as stored values are; 0 when unknown.
func parentStart(t *testing.T) int64 {
	t.Helper()
	start, ok := jobstore.ProcessStart(os.Getppid())
	if !ok {
		return 0
	}
	return start.UnixMilli()
}

func TestInstanceDead(t *testing.T) {
	t.Parallel()
	self := os.Getpid()
	now := time.Now().UnixMilli()

	tests := map[string]struct {
		instanceID string
		pid        int
		startedAt  int64
		want       bool
	}{
		"this process":                        {instanceID: "self", pid: self, startedAt: now, want: false},
		"this pid under another instance":     {instanceID: "before-reload", pid: self, startedAt: now, want: true},
		"a process that exited":               {instanceID: "other", pid: exitedPid(t), startedAt: now, want: true},
		"another process that is still alive": {instanceID: "other", pid: os.Getppid(), startedAt: now, want: false},
		"no start time recorded":              {instanceID: "other", pid: os.Getppid(), want: false},
		"the start time it recorded":          {instanceID: "other", pid: os.Getppid(), startedAt: parentStart(t), want: false},
		"no pid recorded":                     {instanceID: "other", pid: 0, startedAt: now, want: true},
	}
	if _, ok := jobstore.ProcessStart(os.Getppid()); ok {
		tests["a pid reused by a process that started later"] = struct {
			instanceID string
			pid        int
			startedAt  int64
			want       bool
		}{instanceID: "other", pid: os.Getppid(), startedAt: 1, want: true}
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, jobstore.InstanceDead(tt.instanceID, tt.pid, tt.startedAt, "self"))
		})
	}
}

func TestProcessStartOfThisProcess(t *testing.T) {
	t.Parallel()
	start, ok := jobstore.ProcessStart(os.Getpid())
	if !ok {
		t.Skip("process start times aren't known on this platform")
	}
	require.False(t, start.After(time.Now()))
	require.WithinDuration(t, time.Now(), start, time.Hour)
}
