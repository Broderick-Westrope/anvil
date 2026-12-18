package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

const chiefTestExe = "/bin/anvil"

func chiefHostTestData(t *testing.T, holderPid int) string {
	t.Helper()
	globalData := t.TempDir()
	t.Setenv("ANVIL_GLOBAL_DATA", globalData)
	lease, err := holdChiefLease(globalData, 0)
	require.NoError(t, err)
	t.Cleanup(lease.release)
	require.NoError(t, lease.record(chiefHolder{
		Pid: holderPid, StartedAt: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), WorkingDir: "/work/chief",
	}))
	return globalData
}

func readyChiefEndpoint(t *testing.T, globalData string, ep api.Endpoint) {
	t.Helper()
	runDir := filepath.Join(globalData, "run")
	require.NoError(t, os.MkdirAll(runDir, 0o700))
	ep.Key = hosts.ChiefKey
	ep.State = api.HostReady
	require.NoError(t, hosts.WriteEndpoint(runDir, ep))
}

func TestAClientRefusesAChiefLeaseNoChiefHostHoldsAtOnce(t *testing.T) {
	chiefHostTestData(t, 4242)
	begun := time.Now()

	_, err := ensureChiefHost(t.Context(), hostSpawn{executable: chiefTestExe, dir: t.TempDir(), chief: &chiefSpawn{}})

	require.ErrorIs(t, err, errChiefRunning)
	require.ErrorContains(t, err, "chief already running (pid 4242, started 2026-12-18 09:00:00 UTC, in /work/chief)")
	require.Less(t, time.Since(begun), 2*time.Second)
}

func TestAClientAttachesToTheRunningChiefHost(t *testing.T) {
	tests := map[string]chiefSpawn{
		"plain":                      {},
		"with --cwd at the chief":    {moveTo: "/work/chief"},
		"from another pane than its": {herdrPane: "w9:p9"},
	}
	for name, spawn := range tests {
		t.Run(name, func(t *testing.T) {
			globalData := chiefHostTestData(t, 4242)
			readyChiefEndpoint(t, globalData, api.Endpoint{PID: 4242, Executable: chiefTestExe, Socket: "/chief.sock", WorkingDir: "/work/chief"})

			ep, err := ensureChiefHost(t.Context(), hostSpawn{executable: chiefTestExe, dir: t.TempDir(), chief: &spawn})

			require.NoError(t, err)
			require.Equal(t, "/chief.sock", ep.Socket)
		})
	}
}

func TestAClientRefusesAChiefHostItCantAttachTo(t *testing.T) {
	tests := map[string]struct {
		endpoint api.Endpoint
		spawn    chiefSpawn
		want     string
	}{
		"another executable's chief host": {
			endpoint: api.Endpoint{PID: 4242, Executable: "/other/anvil"},
			want:     "chief already running (pid 4242,",
		},
		"a ready endpoint left by a host that isn't the holder": {
			endpoint: api.Endpoint{PID: 999, Executable: chiefTestExe},
			want:     "chief already running (pid 4242,",
		},
		"--fresh": {
			endpoint: api.Endpoint{PID: 4242, Executable: chiefTestExe},
			spawn:    chiefSpawn{fresh: true},
			want:     "can't start a fresh chief while the chief host runs; stop it first with anvil hosts stop chief",
		},
		"--cwd that moves the chief": {
			endpoint: api.Endpoint{PID: 4242, Executable: chiefTestExe},
			spawn:    chiefSpawn{moveTo: "/work/new"},
			want:     "can't move the chief to /work/new while the chief host runs in /work/chief; stop it first with anvil hosts stop chief",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			globalData := chiefHostTestData(t, 4242)
			tc.endpoint.WorkingDir = "/work/chief"
			tc.endpoint.Socket = "/chief.sock"
			readyChiefEndpoint(t, globalData, tc.endpoint)

			_, err := ensureChiefHost(t.Context(), hostSpawn{executable: chiefTestExe, dir: t.TempDir(), chief: &tc.spawn})

			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestRootChiefUsesTheChiefHostByDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hosts don't run on Windows")
	}
	exe, err := hostExecutable()
	require.NoError(t, err)
	moveTo := realDir(t)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(moveTo, link))
	tests := map[string]struct {
		args []string
		want string
	}{
		"--fresh":      {args: []string{"--chief", "--fresh"}, want: "can't start a fresh chief while the chief host runs"},
		"--cwd":        {args: []string{"--chief", "--cwd", moveTo}, want: "can't move the chief to " + moveTo + " while"},
		"a --cwd link": {args: []string{"--chief", "--cwd", link}, want: "can't move the chief to " + moveTo + " while"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			notGoRun(t)
			t.Setenv("ANVIL_STANDALONE", "")
			globalData := chiefHostTestData(t, os.Getpid())
			readyChiefEndpoint(t, globalData, api.Endpoint{PID: os.Getpid(), Executable: exe, Socket: "/chief.sock", WorkingDir: "/work/chief"})

			err := runRoot(t, globalData, tc.args...)

			require.ErrorContains(t, err, tc.want)
		})
	}
}

// notGoRun points the go run build roots away from the test binary, which
// go test builds where go run would, so the root command runs as a host
// client.
func notGoRun(t *testing.T) {
	t.Helper()
	t.Setenv("GOTMPDIR", "")
	t.Setenv("TMPDIR", t.TempDir())
}
