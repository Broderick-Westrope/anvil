package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func runHostsCommand(t *testing.T, c *cobra.Command, args ...string) (string, error) {
	t.Helper()
	cmd := &cobra.Command{Use: c.Use, Args: c.Args, RunE: c.RunE, SilenceUsage: true, SilenceErrors: true}
	for _, name := range []string{"cwd", "data-dir", "session"} {
		cmd.Flags().String(name, "", "")
	}
	cmd.Flags().Bool("debug", false, "")
	cmd.Flags().Bool("chief", false, "")
	var out bytes.Buffer
	cmd.SetIn(&bytes.Buffer{})
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func readyHost(t *testing.T, ep api.Endpoint) api.Endpoint {
	t.Helper()
	runDir := apiserver.RunDir(config.GlobalDataDir())
	release, err := hosts.Claim(runDir, ep.Key)
	require.NoError(t, err)
	t.Cleanup(release.Release)
	ep.State = api.HostReady
	require.NoError(t, hosts.WriteEndpoint(runDir, ep))
	return ep
}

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

func TestHostsListsRunningHostsWithTheirState(t *testing.T) {
	skipWithoutHosts(t)
	f := branchfixture.New(t)
	dataDir := config.GlobalDataDir()
	runDir := apiserver.RunDir(dataDir)
	release, err := hosts.Claim(runDir, "k1")
	require.NoError(t, err)
	t.Cleanup(release.Release)
	l, err := apiserver.New(f.Context, f.Workspace, "build-7").ListenHost(dataDir, apiserver.HostOptions{Key: "k1", Executable: "/bin/anvil"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.StopServing() })
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "gone", PID: 9, WorkingDir: "/gone", State: api.HostReady}))

	out, err := runHostsCommand(t, hostsCmd)

	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 2, out)
	require.Equal(t, []string{"KEY", "PID", "STATE", "BUILD", "BUSY", "QUEUED", "JOBS", "DIRECTORY"}, strings.Fields(lines[0]))
	require.Equal(t, []string{"k1", strconv.Itoa(os.Getpid()), "ready", "build-7", "no", "0", "0", l.Endpoint.WorkingDir}, strings.Fields(lines[1]))
}

func TestHostsWithNoneRunningSaysSo(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())

	out, err := runHostsCommand(t, hostsCmd)

	require.NoError(t, err)
	require.Equal(t, "No Anvil hosts are running.\n", out)
}

func TestHostsEnsureSessionOfALeadOrTheChiefPrintsTheChiefHost(t *testing.T) {
	skipWithoutHosts(t)
	tests := map[string]func(chief, lead session.Session) string{
		"the chief's session": func(chief, _ session.Session) string { return chief.ID },
		"a lead's session":    func(_, lead session.Session) string { return lead.ID },
	}
	for name, pick := range tests {
		t.Run(name, func(t *testing.T) {
			globalData := chiefHostTestData(t, os.Getpid())
			exe, err := hostExecutable()
			require.NoError(t, err)
			readyChiefEndpoint(t, globalData, api.Endpoint{PID: os.Getpid(), Executable: exe, Socket: "/chief.sock", WorkingDir: "/work/chief"})
			chiefDir := hostDirOf(t, t.TempDir())
			readyHost(t, api.Endpoint{Key: plainHostKey(t, chiefDir), PID: 42, Socket: "/plain", WorkingDir: chiefDir})
			sessionID := pick(storeChiefAndLead(t, chiefDir))

			out, err := runHostsCommand(t, hostsEnsureCmd, "--session", sessionID)

			require.NoError(t, err)
			require.Equal(t, "/chief.sock", decodeEndpoint(t, out).Socket)
		})
	}
}

func TestHostsEnsureChiefPrintsTheRunningChiefHost(t *testing.T) {
	skipWithoutHosts(t)
	globalData := chiefHostTestData(t, os.Getpid())
	exe, err := hostExecutable()
	require.NoError(t, err)
	readyChiefEndpoint(t, globalData, api.Endpoint{PID: os.Getpid(), Executable: exe, Socket: "/chief.sock", WorkingDir: "/work/chief"})

	out, err := runHostsCommand(t, hostsEnsureCmd, "--chief")

	require.NoError(t, err)
	require.Equal(t, "/chief.sock", decodeEndpoint(t, out).Socket)
}

func TestHostsEnsureChiefWithoutATerminalStartsNoHost(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())

	_, err := runHostsCommand(t, hostsEnsureCmd, "--chief")

	require.EqualError(t, err, "no chief host runs; run anvil --chief from a terminal to start one")
	require.False(t, hosts.Running(apiserver.RunDir(config.GlobalDataDir()), hosts.ChiefKey))
}

func TestHostsEnsureSaysWhenTheDirectoryIsGone(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	gone := hostDirOf(t, t.TempDir()) + "/wt"

	_, err := runHostsCommand(t, hostsEnsureCmd, "--cwd", gone)

	require.ErrorIs(t, err, hosts.ErrDirGone)
	require.ErrorContains(t, err, gone)
}

func TestHostsEnsureRefusesAHostWhoseDirectoryWasReplaced(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := hostDirOf(t, t.TempDir())
	readyHost(t, api.Endpoint{Key: plainHostKey(t, dir), PID: 42, Socket: "/s", WorkingDir: dir, DirID: "1:2"})

	_, err := runHostsCommand(t, hostsEnsureCmd, "--cwd", dir)

	require.ErrorIs(t, err, hosts.ErrDirGone)
}

type fakeHostCalls struct {
	jobs      []api.Job
	turns     []string
	queued    map[string][]api.QueuedItem
	stopped   []map[string]bool
	reloaded  []map[string]bool
	reloadErr error
}

func (h *fakeHostCalls) Call(_ context.Context, method string, params, result any) (string, error) {
	switch method {
	case "instance.reload_preview":
		*result.(*api.ReloadPreview) = api.ReloadPreview{JobsToKill: h.jobs, TurnsToStop: h.turns, QueuedBySession: h.queued}
	case "instance.stop":
		h.stopped = append(h.stopped, params.(map[string]bool))
	case "instance.reload":
		h.reloaded = append(h.reloaded, params.(map[string]bool))
		return "", h.reloadErr
	default:
		return "", fmt.Errorf("unexpected call %s", method)
	}
	return "", nil
}

func stoppableHost(t *testing.T, dir string, jobs ...api.Job) (*fakeHostCalls, func(string) hostCaller) {
	t.Helper()
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	ep := readyHost(t, api.Endpoint{Key: "k1", PID: 42, Socket: "/k1.sock", WorkingDir: dir})
	calls := &fakeHostCalls{jobs: jobs}
	return calls, func(socket string) hostCaller {
		require.Equal(t, ep.Socket, socket)
		return calls
	}
}

func runHostsStop(t *testing.T, dial func(string) hostCaller, answer string, args ...string) (string, error) {
	t.Helper()
	cmd := &cobra.Command{Use: hostsStopCmd.Use, Args: hostsStopCmd.Args, SilenceUsage: true, SilenceErrors: true}
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return runHostsStopWith(cmd, args, dial) }
	cmd.Flags().Bool("yes", false, "")
	var out bytes.Buffer
	cmd.SetIn(strings.NewReader(answer))
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestHostsStopListsTheJobsItWillKillAndStopsTheHostOnYes(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir, api.Job{ID: "J7", Command: "npm run dev"})

	out, err := runHostsStop(t, dial, "y\n", dir)

	require.NoError(t, err)
	require.Contains(t, out, "J7  npm run dev")
	require.Equal(t, []map[string]bool{{"confirmed": true}}, calls.stopped)
}

func TestHostsStopLeavesTheHostRunningUnlessToldYes(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir)

	out, err := runHostsStop(t, dial, "\n", "k1")

	require.NoError(t, err)
	require.Contains(t, out, "Left the host running")
	require.Empty(t, calls.stopped)
}

func TestHostsStopWithYesDoesNotAsk(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir)

	out, err := runHostsStop(t, dial, "", "--yes", dir)

	require.NoError(t, err)
	require.NotContains(t, out, "[y/N]")
	require.Len(t, calls.stopped, 1)
}

func TestHostsStopSaysWhenNoHostRunsThere(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	dir := hostDirOf(t, t.TempDir())

	_, err := runHostsStop(t, func(string) hostCaller { return &fakeHostCalls{} }, "", "--yes", dir)

	require.ErrorContains(t, err, "no Anvil host runs for "+dir)
}

func TestHostsStopSaysWhenNoHostRunsForThatDirectoryThoughOthersDo(t *testing.T) {
	skipWithoutHosts(t)
	other := hostDirOf(t, t.TempDir())
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, other)

	_, err := runHostsStop(t, dial, "", "--yes", dir)

	require.ErrorContains(t, err, "no Anvil host runs for "+dir)
	require.Empty(t, calls.stopped)
}

func runHostsRestart(t *testing.T, dial func(string) hostCaller, answer string, args ...string) (string, error) {
	t.Helper()
	cmd := &cobra.Command{Use: hostsRestartCmd.Use, Args: hostsRestartCmd.Args, SilenceUsage: true, SilenceErrors: true}
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return runHostsRestartWith(cmd, args, dial) }
	cmd.Flags().Bool("yes", false, "")
	var out bytes.Buffer
	cmd.SetIn(strings.NewReader(answer))
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestHostsRestartListsTheJobsItWillKillAndRestartsTheHostOnYes(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir, api.Job{ID: "J7", Command: "npm run dev"})

	out, err := runHostsRestart(t, dial, "y\n", dir)

	require.NoError(t, err)
	require.Contains(t, out, "Restarting the host for "+dir+" kills these shell jobs:\n  J7  npm run dev")
	require.Contains(t, out, "Restart it? [y/N]")
	require.Contains(t, out, "The host for "+dir+" is restarting.")
	require.Equal(t, []map[string]bool{{"confirmed": true}}, calls.reloaded)
	require.Empty(t, calls.stopped)
}

func TestHostsRestartLeavesTheHostRunningUnlessToldYes(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir)

	out, err := runHostsRestart(t, dial, "\n", "k1")

	require.NoError(t, err)
	require.Contains(t, out, "Left the host running")
	require.Empty(t, calls.reloaded)
}

func TestHostsRestartWithYesDoesNotAsk(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir)

	out, err := runHostsRestart(t, dial, "", "--yes", dir)

	require.NoError(t, err)
	require.NotContains(t, out, "[y/N]")
	require.Len(t, calls.reloaded, 1)
}

func TestHostsRestartSaysWhyTheNewBinaryWasRefused(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir)
	calls.reloadErr = &api.Error{Reason: api.ReasonPreflightFailed, Message: "new binary failed its check: exit status 2"}

	_, err := runHostsRestart(t, dial, "", "--yes", dir)

	require.ErrorContains(t, err, "restart the host for "+dir+": new binary failed its check: exit status 2")
}

func TestHostsRestartPassesOnAnyOtherRefusal(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir)
	calls.reloadErr = &api.Error{Reason: api.ReasonRestarting, Message: "the host is already restarting"}

	_, err := runHostsRestart(t, dial, "", "--yes", dir)

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonRestarting, wire.Reason)
}

func TestHostsStopSaysWhatItParksAndThatOnlyTheNextHostResumesIt(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir)
	calls.turns = []string{"s1", "s2"}
	calls.queued = map[string][]api.QueuedItem{"s1": {{ID: "q1"}, {ID: "q2"}}, "s3": {{ID: "q3"}}}

	out, err := runHostsStop(t, dial, "y\n", dir)

	require.NoError(t, err)
	require.Contains(t, out, "2 running turns stop after their step and 3 queued prompts are kept")
	require.Contains(t, out, "they resume when the next host for "+dir+" starts")
}

func TestHostsStopSaysNothingIsParkedWhenNothingIs(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	_, dial := stoppableHost(t, dir)

	out, err := runHostsStop(t, dial, "y\n", dir)

	require.NoError(t, err)
	require.NotContains(t, out, "resume when")
}

func TestHostsStopCountsOneParkedTurnAndPromptInTheSingular(t *testing.T) {
	skipWithoutHosts(t)
	dir := hostDirOf(t, t.TempDir())
	calls, dial := stoppableHost(t, dir)
	calls.turns = []string{"s1"}
	calls.queued = map[string][]api.QueuedItem{"s1": {{ID: "q1"}}}

	out, err := runHostsStop(t, dial, "y\n", dir)

	require.NoError(t, err)
	require.Contains(t, out, "1 running turn stops after its step and 1 queued prompt is kept")
}

func TestHostsStopSaysWhatItParksWhenOnlyOneKindIsParked(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		preview api.ReloadPreview
		want    string
	}{
		"only turns": {
			preview: api.ReloadPreview{TurnsToStop: []string{"s1"}},
			want:    "1 running turn stops after its step and 0 queued prompts are kept; they resume when the next host for /work starts.\n",
		},
		"only queued prompts": {
			preview: api.ReloadPreview{QueuedBySession: map[string][]api.QueuedItem{"s1": {{ID: "q1"}}}},
			want:    "0 running turns stop after their step and 1 queued prompt is kept; they resume when the next host for /work starts.\n",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer

			describeParked(&out, "/work", tc.preview)

			require.Equal(t, tc.want, out.String())
		})
	}
}

func TestACallerUnderALiveAnvilInstanceRunsUnderAnvil(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	require.False(t, runsUnderAnvil(t.Context()), "no instance is registered")
	parent := os.Getppid()
	token, ok := jobstore.StartToken(parent)
	if !ok {
		t.Skip("without start tokens a registered pid needs a fresh heartbeat")
	}
	conn, err := db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	now := time.Now().UnixMilli()
	require.NoError(t, db.New(conn).UpsertAnvilInstance(t.Context(), db.UpsertAnvilInstanceParams{
		ID: "parent", Pid: int64(parent), StartedAt: now, HeartbeatAt: now, StartToken: token,
	}))
	require.NoError(t, db.ReleaseGlobal())

	require.True(t, runsUnderAnvil(t.Context()))
}

func TestHostsAsksEachHostAtOnce(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	runDir := apiserver.RunDir(config.GlobalDataDir())
	for _, key := range []string{"k1", "k2", "k3"} {
		release, err := hosts.Claim(runDir, key)
		require.NoError(t, err)
		t.Cleanup(release.Release)
		require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: key, Socket: silentSocket(t), State: api.HostReady}))
	}
	start := time.Now()

	out, err := runHostsCommand(t, hostsCmd)

	require.NoError(t, err)
	require.Len(t, strings.Split(strings.TrimSpace(out), "\n"), 4, out)
	require.Less(t, time.Since(start), 2*hostActivityTimeout, "three silent hosts are waited on together")
}

func silentSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hosts")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir + "/s.sock"
}

func silentSocket(t *testing.T) string {
	t.Helper()
	socket := silentSocketPath(t)
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	return socket
}

// activityHost serves instance.get and then events on a socket, as a host
// answers anvil hosts.
func activityHost(t *testing.T, events ...api.Event) string {
	t.Helper()
	socket := silentSocketPath(t)
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/call/instance.get", func(w http.ResponseWriter, _ *http.Request) {
		result, _ := json.Marshal(api.InstanceState{Busy: true, QueuedTotal: 3})
		_ = json.NewEncoder(w).Encode(api.CallResponse{Result: result})
	})
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		for _, ev := range events {
			data, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return socket
}

func TestHostsCountsTheJobsAHostsSnapshotShowsRunning(t *testing.T) {
	t.Parallel()
	skipWithoutHosts(t)
	snapshot := func(jobs ...api.Job) api.Event {
		data, err := json.Marshal(api.Snapshot{Scopes: map[string]api.ScopeSnapshot{api.ScopeProject: {Jobs: jobs}}})
		require.NoError(t, err)
		return api.Event{Type: api.EventSnapshot, Data: data}
	}
	tests := map[string]struct {
		events []api.Event
		want   string
	}{
		"running, done and removed jobs": {
			events: []api.Event{snapshot(
				api.Job{ID: "J1"}, api.Job{ID: "J2", Done: true}, api.Job{ID: "J3", Removed: true}, api.Job{ID: "J4"},
			)},
			want: "2",
		},
		"a snapshot it can't read": {
			events: []api.Event{{Type: api.EventSnapshot, Data: json.RawMessage(`"jobs"`)}},
			want:   "?",
		},
		"another event before the snapshot": {
			events: []api.Event{{Type: "job", Data: json.RawMessage(`{}`)}, snapshot(api.Job{ID: "J1"})},
			want:   "?",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			socket := activityHost(t, tc.events...)

			busy, queued, jobs := hostActivity(t.Context(), api.Endpoint{Socket: socket})

			require.Equal(t, []string{"yes", "3", tc.want}, []string{busy, queued, jobs})
		})
	}
}

func TestACallerHasATerminalOnlyWhenAStreamIsAFileAndATerminalIsThere(t *testing.T) {
	t.Parallel()
	file, err := os.Create(filepath.Join(t.TempDir(), "stream"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	tests := map[string]struct {
		in, out any
		tty     bool
		want    bool
	}{
		"neither stream is a file":          {in: &bytes.Buffer{}, out: &bytes.Buffer{}, tty: true},
		"a file on stdin":                   {in: file, out: &bytes.Buffer{}, tty: true, want: true},
		"a file on stdout":                  {in: &bytes.Buffer{}, out: file, tty: true, want: true},
		"files but no controlling terminal": {in: file, out: file},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := hasTerminal([]any{tc.in, tc.out}, func() bool { return tc.tty })

			require.Equal(t, tc.want, got)
		})
	}
}

func TestTheControllingTerminalIsThereWhenItOpens(t *testing.T) {
	t.Parallel()
	tty, err := os.Open("/dev/tty")
	if err == nil {
		_ = tty.Close()
	}

	require.Equal(t, err == nil, controllingTerminal())
}
