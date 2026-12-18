package cmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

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
	want := readyHost(t, api.Endpoint{Key: "holder", PID: 43, Executable: clientBase(t, cwd).executable, Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{"s0", "s1"}})
	var out bytes.Buffer

	host, err := chooseClientHost(t.Context(), &out, clientBase(t, cwd), "s1")

	require.NoError(t, err)
	require.Equal(t, "holder", host.key)
	ep, err := host.first(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, ep)
	require.Equal(t, "Session s1 runs in the host for /elsewhere; attaching there.\n", out.String())
}

func TestAClientOfASessionHeldByAnotherExecutableIsRefused(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	cwd := hostDirOf(t, t.TempDir())
	readyHost(t, api.Endpoint{Key: "holder", PID: 43, Executable: "/opt/other/anvil", Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{"s1"}})

	_, err := chooseClientHost(t.Context(), io.Discard, clientBase(t, cwd), "s1")

	require.ErrorContains(t, err, "/opt/other/anvil")
}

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
	want := readyHost(t, api.Endpoint{Key: "holder", PID: 43, Executable: clientBase(t, cwd).executable, Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{sess.ID}})
	prefix := session.HashID(sess.ID)[:8]
	var out bytes.Buffer

	host, err := chooseClientHost(t.Context(), &out, clientBase(t, cwd), prefix)

	require.NoError(t, err)
	ep, err := host.first(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, ep)
	require.Equal(t, "Session "+prefix+" runs in the host for /elsewhere; attaching there.\n", out.String())
}

func storeChiefAndLead(t *testing.T, dir string) (chief, lead session.Session) {
	t.Helper()
	ctx := t.Context()
	conn, err := db.ConnectGlobal(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.ReleaseGlobal()) }()
	sessions := session.NewService(db.New(conn), conn)
	chief, err = sessions.CreateChiefSession(ctx, "Chief of staff", dir)
	require.NoError(t, err)
	lead, err = sessions.CreateTaskSession(ctx, session.AgentToolSessionID("m1", "call1"), chief.ID, "Fix the leak")
	require.NoError(t, err)
	_, err = sessions.CreateLeadSubagent(ctx, session.Subagent{
		SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	return chief, lead
}

func TestAClientOfALeadOrTheChiefAttachesToTheChiefHost(t *testing.T) {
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
			cwd := hostDirOf(t, t.TempDir())
			readyHost(t, api.Endpoint{Key: plainHostKey(t, cwd), PID: 42, Socket: "/plain", WorkingDir: cwd})
			sessionID := pick(storeChiefAndLead(t, "/work/chief"))
			var out bytes.Buffer

			host, err := chooseClientHost(t.Context(), &out, clientBase(t, cwd), sessionID)

			require.NoError(t, err)
			require.Equal(t, hosts.ChiefKey, host.key)
			ep, err := host.first(t.Context())
			require.NoError(t, err)
			require.Equal(t, "/chief.sock", ep.Socket)
			require.Equal(t, "Session "+sessionID+" runs in the chief host; attaching there.\n", out.String())
		})
	}
}

func TestAClientOfASessionNoHostHoldsAttachesToItsDirectorysHost(t *testing.T) {
	skipWithoutHosts(t)
	tests := map[string]struct {
		clientInSessionDir bool
	}{
		"from another directory":   {},
		"with --there, in its own": {clientInSessionDir: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
			sessionDir := hostDirOf(t, t.TempDir())
			cwd := hostDirOf(t, t.TempDir())
			if tc.clientInSessionDir {
				cwd = sessionDir
			}
			sess := storeSession(t, sessionDir)
			readyHost(t, api.Endpoint{Key: "holder", PID: 43, Socket: "/holder", WorkingDir: "/elsewhere", SessionIDs: []string{"other"}})
			want := readyHost(t, api.Endpoint{Key: plainHostKey(t, cwd), PID: 42, Socket: "/plain", WorkingDir: cwd})
			var out bytes.Buffer

			host, err := chooseClientHost(t.Context(), &out, clientBase(t, cwd), sess.ID)

			require.NoError(t, err)
			require.Equal(t, want.Key, host.key)
			ep, err := host.first(t.Context())
			require.NoError(t, err)
			require.Equal(t, want, ep)
			require.Empty(t, out.String())
		})
	}
}

func TestAClientWithoutASessionAttachesToItsDirectorysHost(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	cwd := hostDirOf(t, t.TempDir())
	want := readyHost(t, api.Endpoint{Key: plainHostKey(t, cwd), PID: 42, Socket: "/plain", WorkingDir: cwd})

	host, err := chooseClientHost(t.Context(), io.Discard, clientBase(t, cwd), "")

	require.NoError(t, err)
	ep, err := host.again(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, ep)
}

func TestAClientOfAHeldSessionFindsItsDirectorysHostOnceTheHolderStops(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	runDir := apiserver.RunDir(config.GlobalDataDir())
	cwd := hostDirOf(t, t.TempDir())
	holderDir := hostDirOf(t, t.TempDir())
	readyHost(t, api.Endpoint{Key: plainHostKey(t, cwd), PID: 42, Socket: "/plain", WorkingDir: cwd})
	want := readyHost(t, api.Endpoint{Key: plainHostKey(t, holderDir), PID: 44, Socket: "/restarted", WorkingDir: holderDir})
	release, err := hosts.Claim(runDir, "holder")
	require.NoError(t, err)
	require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "holder", PID: 43, Executable: clientBase(t, cwd).executable, Socket: "/holder", WorkingDir: holderDir, State: api.HostReady, SessionIDs: []string{"s1"}}))
	host, err := chooseClientHost(t.Context(), io.Discard, clientBase(t, cwd), "s1")
	require.NoError(t, err)

	release.Release()

	for name, reach := range map[string]func(context.Context) (api.Endpoint, error){"first": host.first, "again": host.again} {
		ep, err := reach(t.Context())
		require.NoError(t, err, name)
		require.Equal(t, want, ep, name)
	}
}

func TestAClientOfASessionItsOwnDirectorysHostHoldsSaysNothing(t *testing.T) {
	skipWithoutHosts(t)
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
	cwd := hostDirOf(t, t.TempDir())
	want := readyHost(t, api.Endpoint{Key: plainHostKey(t, cwd), PID: 42, Socket: "/plain", WorkingDir: cwd, SessionIDs: []string{"s1"}})
	var out bytes.Buffer

	host, err := chooseClientHost(t.Context(), &out, clientBase(t, cwd), "s1")

	require.NoError(t, err)
	ep, err := host.first(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, ep)
	require.Empty(t, out.String())
}
