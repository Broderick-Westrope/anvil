package apiserver_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestAHostListensUnderItsKeyAndSaysItIsReady(t *testing.T) {
	f := branchfixture.New(t)
	dataDir := t.TempDir()
	s := apiserver.New(f.Context, f.Workspace, "test-build")

	l, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1", Executable: "/bin/anvil", EnvDigest: "d1", DirID: "7:42"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })

	ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
	require.NoError(t, err)
	require.Equal(t, api.HostReady, ep.State)
	require.Equal(t, "k1", ep.Key)
	require.Equal(t, "/bin/anvil", ep.Executable)
	require.Equal(t, os.Getpid(), ep.PID)
	require.Equal(t, api.Protocol, ep.Protocol)
	require.Equal(t, "d1", ep.EnvDigest)
	require.Equal(t, "7:42", ep.DirID)

	info, err := apiclient.New(ep.Socket, "test").Info(t.Context())
	require.NoError(t, err)
	require.Equal(t, "test-build", info.BuildID)
}

// longDataDir is a data dir whose run dir is too long for a socket path,
// so binding falls back to a socket directory under $TMPDIR, which the test
// points at a fresh short directory.
func longDataDir(t *testing.T) (dataDir, socketDir string) {
	t.Helper()
	tmp, err := os.MkdirTemp("/tmp", "anv")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	t.Setenv("TMPDIR", tmp)
	return filepath.Join(t.TempDir(), strings.Repeat("d", 100)), filepath.Join(tmp, fmt.Sprintf("anvil-%d", os.Getuid()))
}

func TestTheFallbackSocketDirIsTightenedToTheUserOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	dataDir, socketDir := longDataDir(t)
	require.NoError(t, os.Mkdir(socketDir, 0o755))
	f := branchfixture.New(t)
	s := apiserver.New(f.Context, f.Workspace, "test-build")

	l, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })

	require.Equal(t, socketDir, filepath.Dir(l.Endpoint.Socket))
	require.True(t, strings.HasSuffix(l.Endpoint.Socket, "-k1.sock"), l.Endpoint.Socket)
	info, err := os.Stat(socketDir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestAFallbackSocketDirThatIsASymlinkIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	dataDir, socketDir := longDataDir(t)
	require.NoError(t, os.Symlink(t.TempDir(), socketDir))
	f := branchfixture.New(t)
	s := apiserver.New(f.Context, f.Workspace, "test-build")

	_, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1"})
	require.ErrorContains(t, err, "symlink")
}

func TestAFallbackSocketDirThatIsAFileIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	dataDir, socketDir := longDataDir(t)
	require.NoError(t, os.WriteFile(socketDir, nil, 0o600))
	f := branchfixture.New(t)
	s := apiserver.New(f.Context, f.Workspace, "test-build")

	_, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1"})
	require.ErrorContains(t, err, "isn't a directory")
}

func TestAFallbackSocketDirThatCantBeMadeSaysSo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	dataDir, _ := longDataDir(t)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	f := branchfixture.New(t)
	s := apiserver.New(f.Context, f.Workspace, "test-build")

	_, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1"})
	require.ErrorContains(t, err, "create socket dir")
}

// listenHost serves f as host k1 and returns a client of it and a reader
// of the session_ids in its endpoint file.
func listenHost(t *testing.T, f *branchfixture.Fixture) (*apiclient.Client, func() []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	dataDir := t.TempDir()
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	l, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return apiclient.New(l.Endpoint.Socket, "window"), func() []string {
		ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
		require.NoError(t, err)
		return ep.SessionIDs
	}
}

func requireSessionIDs(t *testing.T, read func() []string, want []string, msg string) {
	t.Helper()
	require.Eventually(t, func() bool { return slices.Equal(read(), want) }, 5*time.Second, 20*time.Millisecond, msg)
}

func TestAHostsEndpointListsTheSessionsClientsView(t *testing.T) {
	c, sessionIDs := listenHost(t, branchfixture.New(t))
	require.Empty(t, sessionIDs())
	sess := createSession(t, c)

	_, err := c.Call(t.Context(), "client.presence", map[string]any{"session_id": sess.ID, "open": true}, nil)
	require.NoError(t, err)
	requireSessionIDs(t, sessionIDs, []string{sess.ID}, "a viewed session is listed")

	_, err = c.Call(t.Context(), "client.presence", map[string]any{"session_id": sess.ID, "open": false}, nil)
	require.NoError(t, err)
	requireSessionIDs(t, sessionIDs, nil, "a session nobody views any more is pruned")
}

func TestAHostsEndpointListsTheSessionsItClaims(t *testing.T) {
	me := jobstore.Runner{InstanceID: "me", PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
	f := branchfixture.New(t, branchfixture.WithRunnerClaims(me))
	c, sessionIDs := listenHost(t, f)
	sess := createSession(t, c)

	release := make(chan struct{})
	f.Provider.Enqueue(branchfixtureHeld("held", release))
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hi"}, nil)
	require.NoError(t, err)
	requireSessionIDs(t, sessionIDs, []string{sess.ID}, "a session the host runs is listed")

	close(release)
	requireSessionIDs(t, sessionIDs, nil, "the claim ends with the run")
}

func TestAHostsEndpointListsTheSessionOfAPendingPrompt(t *testing.T) {
	f := branchfixture.New(t)
	c, sessionIDs := listenHost(t, f)
	result := make(chan permission.RequestResult, 1)
	go func() {
		res, _ := f.Permissions.Request(f.Context, permission.CreatePermissionRequest{
			SessionID: "s-prompt", ToolCallID: "call-1", ToolName: "bash", Action: "execute", Input: "rm -rf build", Path: "/tmp",
		})
		result <- res
	}()
	requireSessionIDs(t, sessionIDs, []string{"s-prompt"}, "a session waiting on a person is listed")

	pending, ok := f.Workspace.PermissionPending()
	require.True(t, ok)
	_, err := c.Call(t.Context(), "permission.answer", map[string]any{"id": pending.ID, "decision": "deny"}, nil)
	require.NoError(t, err)
	<-result
	requireSessionIDs(t, sessionIDs, nil, "the answered prompt's session is pruned")
}

func TestAHostTellsItsOwnerTheHerdrPanesOfItsViewers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	heard := make(chan []string, 4)
	l, err := s.ListenHost(t.TempDir(), apiserver.HostOptions{Key: "chief", OnPanes: func(panes []string) { heard <- panes }})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	c := apiclient.New(l.Endpoint.Socket, "window")
	sess := createSession(t, c)

	_, err = c.Call(t.Context(), "client.presence", map[string]any{"session_id": sess.ID, "open": true, "herdr_pane_id": "w1:p4"}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"w1:p4"}, <-heard)

	_, err = c.Call(t.Context(), "client.presence", map[string]any{"session_id": sess.ID, "open": false, "herdr_pane_id": "w1:p4"}, nil)
	require.NoError(t, err)
	require.Empty(t, <-heard)
}

func TestHostsOfTwoDataDirsWithTheSameKeyGetDifferentFallbackSockets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	dataDir, _ := longDataDir(t)
	otherDataDir := filepath.Join(t.TempDir(), strings.Repeat("e", 100))
	f := branchfixture.New(t)

	first, err := apiserver.New(f.Context, f.Workspace, "test-build").ListenHost(dataDir, apiserver.HostOptions{Key: "chief"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close() })
	second, err := apiserver.New(f.Context, f.Workspace, "test-build").ListenHost(otherDataDir, apiserver.HostOptions{Key: "chief"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Close() })

	require.NotEqual(t, first.Endpoint.Socket, second.Endpoint.Socket)
	_, err = apiclient.New(first.Endpoint.Socket, "test").Info(t.Context())
	require.NoError(t, err, "the second host must not remove the first one's socket")
}

func TestAHostsStateSurvivesItsSessionIDsRewrites(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	dataDir := t.TempDir()
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	l, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	read := func() api.Endpoint {
		ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
		require.NoError(t, err)
		return ep
	}
	c := apiclient.New(l.Endpoint.Socket, "window")
	sess := createSession(t, c)

	l.SetState(api.HostStopping)
	require.Eventually(t, func() bool { return read().State == api.HostStopping }, 5*time.Second, 20*time.Millisecond)
	_, err = c.Call(t.Context(), "client.presence", map[string]any{"session_id": sess.ID, "open": true}, nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return slices.Equal(read().SessionIDs, []string{sess.ID}) }, 5*time.Second, 20*time.Millisecond)

	require.Equal(t, api.HostStopping, read().State, "a session_ids rewrite keeps the state")
}

// openStream keeps an event stream open as client until the test ends or
// the returned func is called, and returns once its snapshot arrives.
func openStream(t *testing.T, socket, client string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	snapshot := make(chan struct{})
	var once sync.Once
	go func() {
		_ = apiclient.New(socket, client).Events(ctx, []string{api.ScopeGlobal}, "", func(api.Event) error {
			once.Do(func() { close(snapshot) })
			return nil
		})
	}()
	<-snapshot
	return cancel
}

func clientCount(t *testing.T, c *apiclient.Client) int {
	t.Helper()
	var got struct {
		Clients int `json:"clients"`
	}
	_, err := c.Call(t.Context(), "client.count", nil, &got)
	require.NoError(t, err)
	return got.Clients
}

func TestClientCountCountsClientsWithAStreamOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	l, err := s.ListenHost(t.TempDir(), apiserver.HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	window := apiclient.New(l.Endpoint.Socket, "w1")
	require.Zero(t, clientCount(t, window))
	require.Zero(t, s.Clients())

	openStream(t, l.Endpoint.Socket, "w1")
	closeSecond := openStream(t, l.Endpoint.Socket, "w2")
	require.Equal(t, 2, clientCount(t, window))

	closeSecond()
	require.Eventually(t, func() bool { return s.Clients() == 1 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, 1, clientCount(t, window), "the window is the last client")
}

func TestInstanceStopConfirmedAsksTheHostToStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	asked := make(chan struct{}, 2)
	l, err := s.ListenHost(t.TempDir(), apiserver.HostOptions{Key: "k1", OnStop: func() { asked <- struct{}{} }})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	c := apiclient.New(l.Endpoint.Socket, "hosts")

	_, err = c.Call(t.Context(), "instance.stop", map[string]any{"confirmed": false}, nil)
	var apiErr *api.Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, api.ReasonBadRequest, apiErr.Reason)
	require.Empty(t, asked, "an unconfirmed stop stops nothing")

	_, err = c.Call(t.Context(), "instance.stop", map[string]any{"confirmed": true}, nil)
	require.NoError(t, err)
	require.Len(t, asked, 1)
}

func TestInstanceStopIsRefusedByAServerThatCantStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	l, err := s.ListenHost(t.TempDir(), apiserver.HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })

	_, err = apiclient.New(l.Endpoint.Socket, "hosts").Call(t.Context(), "instance.stop", map[string]any{"confirmed": true}, nil)

	var apiErr *api.Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, api.ReasonBadRequest, apiErr.Reason)
}

func TestAStoppingHostStopsServingAndKeepsItsEndpointSayingSo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	dataDir := t.TempDir()
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	l, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })

	l.SetState(api.HostStopping)
	require.NoError(t, l.StopServing())

	_, err = apiclient.New(l.Endpoint.Socket, "window").Info(t.Context())
	require.Error(t, err, "the listener is closed")
	ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
	require.NoError(t, err)
	require.Equal(t, api.HostStopping, ep.State, "until the host exits, a client sees it stopping")
}

// runningShellJob starts a published shell job in the process's shell
// manager and returns its ID.
func runningShellJob(t *testing.T) string {
	t.Helper()
	mgr := shell.GetBackgroundShellManager()
	bs, err := mgr.Start(t.Context(), t.TempDir(), nil, "sleep 30", "dev server")
	require.NoError(t, err)
	t.Cleanup(func() { _ = mgr.Kill(bs.ID()) })
	id, err := mgr.Publish(t.Context(), bs.ID(), shell.PublishOptions{SessionID: "s1", Origin: shell.OriginExplicit})
	require.NoError(t, err)
	return id
}

func TestKeepingAJobAtQuitKeepsTheHostUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	c, _ := listenHost(t, f)
	id := runningShellJob(t)
	require.False(t, f.Workspace.App().HasWork(t.Context()))

	_, err := c.Call(t.Context(), "job.keep", map[string]any{"ids": []string{id}}, nil)

	require.NoError(t, err)
	require.True(t, f.Workspace.App().HasWork(t.Context()))
}

func TestStoppingJobsAtQuitKillsThem(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	c, _ := listenHost(t, branchfixture.New(t))
	id := runningShellJob(t)
	bs, ok := shell.GetBackgroundShellManager().Get(id)
	require.True(t, ok)

	_, err := c.Call(t.Context(), "job.kill", map[string]any{"ids": []string{id}}, nil)

	require.NoError(t, err)
	require.True(t, bs.IsDone())
}
