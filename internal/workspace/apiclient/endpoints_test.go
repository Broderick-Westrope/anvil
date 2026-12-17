package apiclient_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/stretchr/testify/require"
)

func TestChiefEndpointsListOnlyLiveInstancesHoldingAChief(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no instance is ever alive on Windows")
	}
	exited := exec.CommandContext(t.Context(), "go", "version")
	require.NoError(t, exited.Run())
	dataDir := t.TempDir()
	run := filepath.Join(dataDir, "run")
	require.NoError(t, os.MkdirAll(filepath.Join(run, "b-unreadable.json"), 0o755))
	writeEndpoint := func(name string, ep any) {
		raw, err := json.Marshal(ep)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(run, name), raw, 0o644))
	}
	self := os.Getpid()
	writeEndpoint("a-not-an-endpoint.txt", api.Endpoint{PID: self, Socket: "txt", ChiefSessionIDs: []string{"c"}})
	require.NoError(t, os.WriteFile(filepath.Join(run, "c-garbled.json"), []byte("{"), 0o644))
	writeEndpoint("d-dead.json", api.Endpoint{PID: exited.Process.Pid, Socket: "dead", ChiefSessionIDs: []string{"c"}})
	writeEndpoint("e-no-chief.json", api.Endpoint{PID: self, Socket: "no-chief"})
	writeEndpoint("f-chief.json", api.Endpoint{PID: self, Socket: "chief", ChiefSessionIDs: []string{"c"}})
	writeEndpoint("g-chief.json", api.Endpoint{PID: self, Socket: "chief-2", ChiefSessionIDs: []string{"c2"}})

	got, err := apiclient.ChiefEndpoints(dataDir)

	require.NoError(t, err)
	sockets := make([]string, 0, len(got))
	for _, ep := range got {
		sockets = append(sockets, ep.Socket)
	}
	require.Equal(t, []string{"chief", "chief-2"}, sockets)
}

func TestChiefEndpointsWithNoRunDirectoryNameIt(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()

	got, err := apiclient.ChiefEndpoints(dataDir)

	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorContains(t, err, filepath.Join(dataDir, "run"))
	require.Nil(t, got)
}
