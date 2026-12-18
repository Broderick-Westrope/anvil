package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestChiefLeaseRefusesASecondHolderNamingTheFirst(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	started := time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)

	lease, err := holdChiefLease(dataDir, 0)
	require.NoError(t, err)
	t.Cleanup(lease.release)
	require.NoError(t, lease.record(chiefHolder{
		Pid: 4242, StartedAt: started, WorkingDir: "/work", HerdrPane: "w1:p2",
	}))

	_, err = holdChiefLease(dataDir, 0)
	require.ErrorIs(t, err, errChiefRunning)
	require.EqualError(t, err,
		"chief already running (pid 4242, started 2026-12-07 09:30:00 UTC, in /work, herdr pane w1:p2); switch to that window or quit it first")
}

func TestARefusedChiefNamesTheChiefHostsAttachedPanes(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)
	tests := map[string]struct {
		panes []string
		want  string
	}{
		"no client attached names the starting pane": {want: "herdr pane w1:p2"},
		"one client":  {panes: []string{"w2:p1"}, want: "attached in herdr pane w2:p1"},
		"two clients": {panes: []string{"w2:p1", "w3:p1"}, want: "attached in herdr panes w2:p1, w3:p1"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dataDir := t.TempDir()
			lease, err := holdChiefLease(dataDir, 0)
			require.NoError(t, err)
			t.Cleanup(lease.release)
			require.NoError(t, lease.record(chiefHolder{
				Pid: 4242, StartedAt: started, WorkingDir: "/work", HerdrPane: "w1:p2", ClientPanes: tc.panes,
			}))

			_, err = holdChiefLease(dataDir, 0)
			require.EqualError(t, err,
				"chief already running (pid 4242, started 2026-12-07 09:30:00 UTC, in /work, "+tc.want+"); switch to that window or quit it first")
		})
	}
}

func TestChiefLeaseIsFreeAgainAfterRelease(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()

	lease, err := holdChiefLease(dataDir, 0)
	require.NoError(t, err)
	lease.release()

	again, err := holdChiefLease(dataDir, 0)
	require.NoError(t, err)
	again.release()
}

func TestChiefLeaseRecordReplacesTheHolderFile(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	lease, err := holdChiefLease(dataDir, 0)
	require.NoError(t, err)
	t.Cleanup(lease.release)

	require.NoError(t, lease.record(chiefHolder{Pid: 1, WorkingDir: "/old"}))
	require.NoError(t, lease.record(chiefHolder{Pid: 2, WorkingDir: "/new"}))

	data, err := os.ReadFile(filepath.Join(dataDir, "chief.json"))
	require.NoError(t, err)
	var got chiefHolder
	require.NoError(t, json.Unmarshal(data, &got))
	require.Equal(t, chiefHolder{Pid: 2, WorkingDir: "/new"}, got)
	entries, err := os.ReadDir(dataDir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	require.ElementsMatch(t, []string{"chief.json", "locks"}, names, "no temp file is left behind")
	_, err = os.Stat(filepath.Join(dataDir, "locks", "chief.lock"))
	require.NoError(t, err)
}

func TestChiefLeaseContentionWithoutAUsableHolderFile(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		holder string
	}{
		"no holder file":    {},
		"a corrupt file":    {holder: `{"pid":`},
		"a holder of pid 0": {holder: `{"pid":0,"working_dir":"/work"}`},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dataDir := t.TempDir()
			lease, err := holdChiefLease(dataDir, 0)
			require.NoError(t, err)
			t.Cleanup(lease.release)
			if tc.holder != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dataDir, "chief.json"), []byte(tc.holder), 0o600))
			}

			_, err = holdChiefLease(dataDir, 0)
			require.ErrorIs(t, err, errChiefRunning)
			require.EqualError(t, err, "chief already running (holder unknown); switch to that window or quit it first")
		})
	}
}

func TestChiefFlagCombinations(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		flags chiefFlags
		want  string
	}{
		"not a chief":         {flags: chiefFlags{sessionID: "x", continueLast: true}},
		"chief alone":         {flags: chiefFlags{chief: true}},
		"chief with session":  {flags: chiefFlags{chief: true, sessionID: "x"}},
		"chief fresh":         {flags: chiefFlags{chief: true, fresh: true}},
		"chief with continue": {flags: chiefFlags{chief: true, continueLast: true}, want: "can't use --chief with --continue: the chief always opens its own session"},
		"fresh alone":         {flags: chiefFlags{fresh: true}, want: "using --fresh requires --chief"},
		"fresh with session":  {flags: chiefFlags{chief: true, fresh: true, sessionID: "x"}, want: "can't use --fresh with --session"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := tc.flags.validate()
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.want)
		})
	}
}

func chiefTestStore(t *testing.T) session.Service {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Connect(t.Context(), dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dir)) })
	return session.NewService(db.New(conn), conn)
}

func TestOpenChiefSessionCreatesAndMarksTheFirst(t *testing.T) {
	t.Parallel()
	sessions := chiefTestStore(t)
	ctx := t.Context()

	sess, err := openChiefSession(ctx, sessions, chiefFlags{chief: true}, "/work")
	require.NoError(t, err)
	require.Equal(t, "/work", sess.WorkingDir)
	marked, err := sessions.ChiefSessionID(ctx)
	require.NoError(t, err)
	require.Equal(t, sess.ID, marked)

	again, err := openChiefSession(ctx, sessions, chiefFlags{chief: true}, "/elsewhere")
	require.NoError(t, err)
	require.Equal(t, sess.ID, again.ID, "the marked chief is reopened")
	require.Equal(t, "/work", again.WorkingDir)
}

func TestOpenChiefSessionAcceptsOnlyTheChiefAsSession(t *testing.T) {
	t.Parallel()
	sessions := chiefTestStore(t)
	ctx := t.Context()
	chief, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)
	other, err := sessions.Create(ctx, "other", "/work")
	require.NoError(t, err)

	got, err := openChiefSession(ctx, sessions, chiefFlags{chief: true, sessionID: session.HashID(chief.ID)[:10]}, "/work")
	require.NoError(t, err)
	require.Equal(t, chief.ID, got.ID)

	_, err = openChiefSession(ctx, sessions, chiefFlags{chief: true, sessionID: other.ID}, "/work")
	require.EqualError(t, err, "can't open "+other.ID+" with --chief: it isn't the chief session; run anvil --chief without --session")
}

func TestOpenChiefSessionRefusesASessionWhenNoneIsMarked(t *testing.T) {
	t.Parallel()
	sessions := chiefTestStore(t)
	ctx := t.Context()
	other, err := sessions.Create(ctx, "other", "/work")
	require.NoError(t, err)

	_, err = openChiefSession(ctx, sessions, chiefFlags{chief: true, sessionID: other.ID}, "/work")
	require.EqualError(t, err, "can't open "+other.ID+" with --chief: it isn't the chief session; run anvil --chief without --session")
	marked, err := sessions.ChiefSessionID(ctx)
	require.NoError(t, err)
	require.Empty(t, marked)
}

func TestOpenChiefSessionCwdMovesTheChief(t *testing.T) {
	t.Parallel()
	sessions := chiefTestStore(t)
	ctx := t.Context()
	chief, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/gone")
	require.NoError(t, err)

	moved, err := openChiefSession(ctx, sessions, chiefFlags{chief: true, cwd: "new"}, "/new")
	require.NoError(t, err)
	require.Equal(t, chief.ID, moved.ID)
	require.Equal(t, "/new", moved.WorkingDir)
	stored, err := sessions.Get(ctx, chief.ID)
	require.NoError(t, err)
	require.Equal(t, "/new", stored.WorkingDir)
}

func TestOpenChiefSessionFreshMovesTheMark(t *testing.T) {
	t.Parallel()
	sessions := chiefTestStore(t)
	ctx := t.Context()
	old, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)

	fresh, err := openChiefSession(ctx, sessions, chiefFlags{chief: true, fresh: true}, "/new")
	require.NoError(t, err)
	require.NotEqual(t, old.ID, fresh.ID)
	require.Equal(t, "/new", fresh.WorkingDir)
	marked, err := sessions.ChiefSessionID(ctx)
	require.NoError(t, err)
	require.Equal(t, fresh.ID, marked)
}

func TestOpenChiefSessionFreshRefusedWithOpenLeads(t *testing.T) {
	t.Parallel()
	sessions := chiefTestStore(t)
	ctx := t.Context()
	old, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)
	lead, err := sessions.CreateTaskSession(ctx, "call-1", old.ID, "Fix the leak")
	require.NoError(t, err)
	_, err = sessions.CreateLeadSubagent(ctx, session.Subagent{
		SessionID: lead.ID, ParentSessionID: old.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: old.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)

	_, err = openChiefSession(ctx, sessions, chiefFlags{chief: true, fresh: true}, "/work")
	require.ErrorIs(t, err, session.ErrChiefHasOpenLeads)
	require.ErrorContains(t, err, "can't start a fresh chief: close the old chief's leads first, or they can't be resumed")
}

// Not parallel: it parses flags into the shared run command.
func TestRunRefusesChief(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, runCmd.Flags().Set("chief", "false")) })
	require.NoError(t, runCmd.Flags().Set("chief", "true"))

	err := runCmd.RunE(runCmd, []string{"hello"})
	require.EqualError(t, err, "anvil run can't be the chief; start it with anvil --chief")
}

func TestTheChiefLeaseIsTakenWhileClientsProbeIt(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	runDir := filepath.Join(dataDir, "run")
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				hosts.Running(runDir, hosts.ChiefKey)
			}
		}
	}()
	defer func() {
		close(stop)
		<-stopped
	}()

	for range 20 {
		lease, err := holdChiefLease(dataDir, 0)
		require.NoError(t, err)
		lease.release()
	}
}
