package cmd

import (
	"bytes"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

// clientBase is the spawn a bare anvil in dir starts its host with.
func clientBase(t *testing.T, dir string) hostSpawn {
	t.Helper()
	exe, err := hostExecutable()
	require.NoError(t, err)
	return hostSpawn{executable: exe, dir: dir, starts: newHostStarts(nil)}
}

func TestAClientOfASessionAttachesToTheHostHoldingIt(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	cwd := hostDirOf(t, t.TempDir())
	readyHost(t, api.Endpoint{Key: plainHostKey(t, cwd), PID: 42, Socket: "/plain", WorkingDir: cwd})
	want := readyHost(t, api.Endpoint{Key: "holder", PID: 43, Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{"s0", "s1"}})
	var out bytes.Buffer

	host, err := chooseClientHost(t.Context(), &out, clientBase(t, cwd), "s1")

	require.NoError(t, err)
	require.Equal(t, "holder", host.key)
	ep, err := host.first(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, ep)
	require.Equal(t, "Session s1 runs in the host for /elsewhere; attaching there.\n", out.String())
}
