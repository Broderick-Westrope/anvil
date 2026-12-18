package cmd

import (
	"bytes"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/session"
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

// storeSession creates a top-level session in dir in the global DB.
func storeSession(t *testing.T, dir string) session.Session {
	t.Helper()
	conn, err := db.ConnectGlobal(t.Context())
	require.NoError(t, err)
	defer func() { require.NoError(t, db.ReleaseGlobal()) }()
	sess, err := session.NewService(db.New(conn), conn).Create(t.Context(), "work", dir)
	require.NoError(t, err)
	return sess
}

func TestAClientOfASessionByHashPrefixAttachesToTheHostHoldingIt(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	cwd := hostDirOf(t, t.TempDir())
	sess := storeSession(t, "/elsewhere")
	readyHost(t, api.Endpoint{Key: plainHostKey(t, cwd), PID: 42, Socket: "/plain", WorkingDir: cwd})
	want := readyHost(t, api.Endpoint{Key: "holder", PID: 43, Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{sess.ID}})
	prefix := session.HashID(sess.ID)[:8]
	var out bytes.Buffer

	host, err := chooseClientHost(t.Context(), &out, clientBase(t, cwd), prefix)

	require.NoError(t, err)
	ep, err := host.first(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, ep)
	require.Equal(t, "Session "+prefix+" runs in the host for /elsewhere; attaching there.\n", out.String())
}
