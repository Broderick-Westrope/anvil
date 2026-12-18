package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"runtime"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// runHostsCommand runs c's RunE as `anvil hosts ...` would, with stdin and
// stdout that aren't terminals.
func runHostsCommand(t *testing.T, c *cobra.Command, args ...string) (string, error) {
	t.Helper()
	cmd := &cobra.Command{Use: c.Use, Args: c.Args, RunE: c.RunE, SilenceUsage: true, SilenceErrors: true}
	for _, name := range []string{"cwd", "data-dir", "session"} {
		cmd.Flags().String(name, "", "")
	}
	cmd.Flags().Bool("debug", false, "")
	var out bytes.Buffer
	cmd.SetIn(&bytes.Buffer{})
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

// readyHost stands in for a running host: it holds the host lock for key
// and writes ep as its ready endpoint until the test ends.
func readyHost(t *testing.T, ep api.Endpoint) api.Endpoint {
	t.Helper()
	runDir := apiserver.RunDir(config.GlobalDataDir())
	release, err := hosts.Claim(runDir, ep.Key)
	require.NoError(t, err)
	t.Cleanup(release)
	ep.State = api.HostReady
	require.NoError(t, hosts.WriteEndpoint(runDir, ep))
	return ep
}

// plainHostKey is the key of the plain host this test binary would start
// for dir.
func plainHostKey(t *testing.T, dir string) string {
	t.Helper()
	exe, err := hostExecutable()
	require.NoError(t, err)
	return hosts.Key(exe, "", dir)
}

func hostDirOf(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := hostDir(dir)
	require.NoError(t, err)
	return resolved
}

func decodeEndpoint(t *testing.T, out string) api.Endpoint {
	t.Helper()
	var ep api.Endpoint
	require.NoError(t, json.Unmarshal([]byte(out), &ep), out)
	return ep
}

func skipWithoutHosts(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hosts don't run on Windows")
	}
}

func TestHostsEnsurePrintsTheRunningHostForTheDirectory(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := hostDirOf(t, t.TempDir())
	want := readyHost(t, api.Endpoint{Key: plainHostKey(t, dir), PID: 42, Socket: "/s", WorkingDir: dir})

	out, err := runHostsCommand(t, hostsEnsureCmd, "--cwd", dir)

	require.NoError(t, err)
	require.Equal(t, want, decodeEndpoint(t, out))
}

func TestHostsEnsureWithoutATerminalStartsNoHost(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := hostDirOf(t, t.TempDir())

	_, err := runHostsCommand(t, hostsEnsureCmd, "--cwd", dir)

	require.ErrorContains(t, err, "no Anvil host runs for "+dir)
	require.False(t, hosts.Running(apiserver.RunDir(config.GlobalDataDir()), plainHostKey(t, dir)))
}

func TestHostsEnsureSessionGoesToTheHostHoldingIt(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := hostDirOf(t, t.TempDir())
	readyHost(t, api.Endpoint{Key: plainHostKey(t, dir), PID: 42, Socket: "/plain", WorkingDir: dir})
	want := readyHost(t, api.Endpoint{Key: "holder", PID: 43, Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{"s0", "s1"}})

	out, err := runHostsCommand(t, hostsEnsureCmd, "--cwd", dir, "--session", "s1")

	require.NoError(t, err)
	require.Equal(t, want, decodeEndpoint(t, out))
}

func TestHostsEnsureSessionNoHostHoldsGoesToItsDirectorysHost(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := hostDirOf(t, t.TempDir())
	conn, err := db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	sess, err := session.NewService(db.New(conn), conn).Create(t.Context(), "work", dir)
	require.NoError(t, err)
	require.NoError(t, db.ReleaseGlobal())
	readyHost(t, api.Endpoint{Key: "holder", PID: 43, Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{"other"}})
	want := readyHost(t, api.Endpoint{Key: plainHostKey(t, dir), PID: 42, Socket: "/plain", WorkingDir: dir})

	out, err := runHostsCommand(t, hostsEnsureCmd, "--cwd", t.TempDir(), "--session", sess.ID)

	require.NoError(t, err)
	require.Equal(t, want, decodeEndpoint(t, out))
}

func TestHostsEnsureSessionByHashPrefixGoesToTheHostHoldingIt(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := hostDirOf(t, t.TempDir())
	conn, err := db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	sess, err := session.NewService(db.New(conn), conn).Create(t.Context(), "work", dir)
	require.NoError(t, err)
	require.NoError(t, db.ReleaseGlobal())
	readyHost(t, api.Endpoint{Key: plainHostKey(t, dir), PID: 42, Socket: "/plain", WorkingDir: dir})
	want := readyHost(t, api.Endpoint{Key: "holder", PID: 43, Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{sess.ID}})

	out, err := runHostsCommand(t, hostsEnsureCmd, "--session", session.HashID(sess.ID))

	require.NoError(t, err)
	require.Equal(t, want, decodeEndpoint(t, out))
}
