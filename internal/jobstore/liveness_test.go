package jobstore_test

import (
	"os"
	"os/exec"
	"runtime"
	"testing"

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

func TestInstanceDead(t *testing.T) {
	t.Parallel()
	self := os.Getpid()

	tests := map[string]struct {
		instanceID string
		pid        int
		want       bool
	}{
		"this process":                        {instanceID: "self", pid: self, want: false},
		"this pid under another instance":     {instanceID: "before-reload", pid: self, want: true},
		"a process that exited":               {instanceID: "other", pid: exitedPid(t), want: true},
		"another process that is still alive": {instanceID: "other", pid: os.Getppid(), want: false},
		"no pid recorded":                     {instanceID: "other", pid: 0, want: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, jobstore.InstanceDead(tt.instanceID, tt.pid, "self"))
		})
	}
}
