package apiclient_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/stretchr/testify/require"
)

// notAnAncestor is a pid no test process descends from.
const notAnAncestor = 999_999

// runDir is a data dir's run dir holding endpoint files for Discover.
type runDir struct {
	t       *testing.T
	dataDir string
	dir     string
	exe     string
}

func newRunDir(t *testing.T) runDir {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("nothing listens on Windows")
	}
	dataDir := t.TempDir()
	exe, err := os.Executable()
	require.NoError(t, err)
	exe, err = filepath.EvalSymlinks(exe)
	require.NoError(t, err)
	dir := filepath.Join(dataDir, "run")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	return runDir{t: t, dataDir: dataDir, dir: dir, exe: exe}
}

// host writes ep as a running host's endpoint, holding its lock until the
// test ends.
func (r runDir) host(ep api.Endpoint) {
	r.t.Helper()
	release, err := hosts.Claim(r.dir, ep.Key)
	require.NoError(r.t, err)
	r.t.Cleanup(release.Release)
	r.staleHost(ep)
}

// staleHost writes ep as the endpoint of a host that no longer runs.
func (r runDir) staleHost(ep api.Endpoint) {
	r.t.Helper()
	ep.State = api.HostReady
	require.NoError(r.t, hosts.WriteEndpoint(r.dir, ep))
}

// window writes ep as a --listen window's pid-named endpoint.
func (r runDir) window(name string, ep api.Endpoint) {
	r.t.Helper()
	raw, err := json.Marshal(ep)
	require.NoError(r.t, err)
	require.NoError(r.t, os.WriteFile(filepath.Join(r.dir, name+".json"), raw, 0o600))
}

// repo makes a real directory, since Discover resolves symlinks.
func repo(t *testing.T, parts ...string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	dir = filepath.Join(append([]string{dir}, parts...)...)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	return dir
}

func TestDiscoverPrefersThePlainHostToAChiefHostInTheSameDirectory(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	dir := repo(t)
	r.host(api.Endpoint{Key: hosts.ChiefKey, PID: notAnAncestor, Socket: "chief", WorkingDir: dir, Executable: r.exe, ChiefSessionIDs: []string{"c"}})
	r.host(api.Endpoint{Key: "plain", PID: notAnAncestor, Socket: "plain", WorkingDir: dir, Executable: r.exe})

	ep, err := apiclient.Discover(r.dataDir, 0, dir)

	require.NoError(t, err)
	require.Equal(t, "plain", ep.Socket)
}

func TestDiscoverPrefersTheInstanceTheCallerRunsUnder(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	dir := repo(t)
	r.host(api.Endpoint{Key: "plain", PID: notAnAncestor, Socket: "plain", WorkingDir: dir, Executable: r.exe})
	r.host(api.Endpoint{Key: "elsewhere", PID: os.Getppid(), Socket: "parent", WorkingDir: repo(t), Executable: "/other/anvil"})

	ep, err := apiclient.Discover(r.dataDir, 0, dir)

	require.NoError(t, err)
	require.Equal(t, "parent", ep.Socket)
}

func TestDiscoverPicksTheDeepestPlainHostContainingTheDirectory(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	top := repo(t)
	sub := filepath.Join(top, "sub")
	require.NoError(t, os.MkdirAll(filepath.Join(sub, "pkg"), 0o755))
	r.host(api.Endpoint{Key: "top", PID: notAnAncestor, Socket: "top", WorkingDir: top, Executable: r.exe})
	r.host(api.Endpoint{Key: "sub", PID: notAnAncestor, Socket: "sub", WorkingDir: sub, Executable: r.exe})
	r.host(api.Endpoint{Key: "other", PID: notAnAncestor, Socket: "other", WorkingDir: repo(t), Executable: r.exe})

	ep, err := apiclient.Discover(r.dataDir, 0, filepath.Join(sub, "pkg"))

	require.NoError(t, err)
	require.Equal(t, "sub", ep.Socket)
}

func TestDiscoverPassesOverAnotherExecutablesHostForTheChiefHost(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	dir := repo(t)
	r.host(api.Endpoint{Key: "dev", PID: notAnAncestor, Socket: "dev", WorkingDir: dir, Executable: "/tmp/anvil-dev"})
	r.host(api.Endpoint{Key: hosts.ChiefKey, PID: notAnAncestor, Socket: "chief", WorkingDir: repo(t), ChiefSessionIDs: []string{"c"}})

	ep, err := apiclient.Discover(r.dataDir, 0, dir)

	require.NoError(t, err)
	require.Equal(t, "chief", ep.Socket)
}

func TestDiscoverPrefersTheChiefHostToAWindow(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	dir := repo(t)
	r.window("1", api.Endpoint{PID: os.Getpid(), Socket: "window", WorkingDir: dir})
	r.host(api.Endpoint{Key: hosts.ChiefKey, PID: notAnAncestor, Socket: "chief", WorkingDir: repo(t)})

	ep, err := apiclient.Discover(r.dataDir, 0, dir)

	require.NoError(t, err)
	require.Equal(t, "chief", ep.Socket)
}

func TestDiscoverFallsBackToTheWindowContainingTheDirectory(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	dir := repo(t)
	r.staleHost(api.Endpoint{Key: "gone", PID: notAnAncestor, Socket: "gone", WorkingDir: dir, Executable: r.exe})
	r.window("1", api.Endpoint{PID: os.Getpid(), Socket: "window", WorkingDir: dir})
	r.window("2", api.Endpoint{PID: os.Getpid(), Socket: "elsewhere", WorkingDir: repo(t)})

	ep, err := apiclient.Discover(r.dataDir, 0, dir)

	require.NoError(t, err)
	require.Equal(t, "window", ep.Socket)
}

func TestDiscoverRefusesToGuessBetweenTwoWindowsInOneDirectory(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	dir := repo(t)
	r.window("1", api.Endpoint{PID: os.Getpid(), Socket: "a", WorkingDir: dir})
	r.window("2", api.Endpoint{PID: os.Getpid(), Socket: "b", WorkingDir: dir})

	_, err := apiclient.Discover(r.dataDir, 0, dir)

	require.ErrorContains(t, err, "several listening instances contain")
}

func TestDiscoverWithNothingContainingTheDirectorySaysSo(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	r.window("1", api.Endpoint{PID: os.Getpid(), Socket: "a", WorkingDir: repo(t)})

	_, err := apiclient.Discover(r.dataDir, 0, repo(t))

	require.ErrorContains(t, err, "no listening Anvil instance contains")
}

func TestDiscoverWithAPidMatchesTheEndpointsPidField(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	r.host(api.Endpoint{Key: "plain", PID: notAnAncestor, Socket: "host", WorkingDir: repo(t)})
	r.window("1", api.Endpoint{PID: os.Getpid(), Socket: "window", WorkingDir: repo(t)})
	tests := map[string]struct {
		pid  int
		want string
	}{
		"a host":   {pid: notAnAncestor, want: "host"},
		"a window": {pid: os.Getpid(), want: "window"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ep, err := apiclient.Discover(r.dataDir, tc.pid, "/")
			require.NoError(t, err)
			require.Equal(t, tc.want, ep.Socket)
		})
	}

	_, err := apiclient.Discover(r.dataDir, 4, "/")
	require.ErrorContains(t, err, "no listening Anvil instance with pid 4")
}

func TestChiefEndpointsListAChiefHostHoldingItsLock(t *testing.T) {
	t.Parallel()
	r := newRunDir(t)
	r.host(api.Endpoint{Key: hosts.ChiefKey, PID: notAnAncestor, Socket: "chief", ChiefSessionIDs: []string{"c"}})
	r.staleHost(api.Endpoint{Key: "old-chief", PID: os.Getpid(), Socket: "stale", ChiefSessionIDs: []string{"c"}})

	got, err := apiclient.ChiefEndpoints(r.dataDir)

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "chief", got[0].Socket)
}
