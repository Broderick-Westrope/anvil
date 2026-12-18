package hosts_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

func TestListReturnsOnlyHostsHoldingTheirLock(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	for _, key := range []string{"b", "a", "copy"} {
		release, err := hosts.Claim(runDir, key)
		require.NoError(t, err)
		t.Cleanup(release.Release)
		require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: key, WorkingDir: "/repo/" + key, State: api.HostReady}))
	}
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "stale", WorkingDir: "/repo/stale"}))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "copy.json"), []byte(`{"key":"a"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "0-notes.txt"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "123.json"), []byte(`{"pid":123,"socket":"/s"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "garbled.json"), []byte("{"), 0o600))

	got, err := hosts.List(runDir)

	require.NoError(t, err)
	var keys []string
	for _, ep := range got {
		keys = append(keys, ep.Key)
	}
	require.Equal(t, []string{"a", "b"}, keys)
}

func TestListWithNoRunDirIsEmpty(t *testing.T) {
	t.Parallel()

	got, err := hosts.List(filepath.Join(t.TempDir(), "run"))

	require.NoError(t, err)
	require.Empty(t, got)
}
