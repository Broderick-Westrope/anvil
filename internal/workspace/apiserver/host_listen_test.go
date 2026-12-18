package apiserver_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestAHostListensUnderItsKeyAndSaysItIsReady(t *testing.T) {
	f := branchfixture.New(t)
	dataDir := t.TempDir()
	s := apiserver.New(f.Context, f.Workspace, "test-build")

	l, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1", Executable: "/bin/anvil", EnvDigest: "d1"})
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

	require.Equal(t, filepath.Join(socketDir, "k1.sock"), l.Endpoint.Socket)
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
