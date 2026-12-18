package apiserver_test

import (
	"os"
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

	l, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1", Executable: "/bin/anvil"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })

	ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
	require.NoError(t, err)
	require.Equal(t, api.HostReady, ep.State)
	require.Equal(t, "k1", ep.Key)
	require.Equal(t, "/bin/anvil", ep.Executable)
	require.Equal(t, os.Getpid(), ep.PID)
	require.Equal(t, api.Protocol, ep.Protocol)

	info, err := apiclient.New(ep.Socket, "test").Info(t.Context())
	require.NoError(t, err)
	require.Equal(t, "test-build", info.BuildID)
}
