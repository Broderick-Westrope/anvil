package session_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// backgroundFixture is a parent with one background subagent call running
// in instance "inst-a".
type backgroundFixture struct {
	svc    session.Service
	conn   *sql.DB
	parent session.Session
	call   session.SubagentCall
	handle string
}

func newBackgroundFixture(t *testing.T) backgroundFixture {
	t.Helper()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Release(dataDir) })
	svc := session.NewService(db.New(conn), conn)

	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg-1$$call-1")
	sub, err := svc.CreateSubagent(t.Context(), session.Subagent{
		SessionID: child.ID, ParentSessionID: parent.ID, Origin: session.SubagentOriginTask,
		AgentType: "fixer", Depth: 2, Provider: "p", Model: "m",
	})
	require.NoError(t, err)
	call := session.SubagentCall{
		ID: child.ID, SessionID: child.ID, Kind: session.SubagentCallNew,
		Background: true, State: session.SubagentCallRunning, InstanceID: "inst-a", Pid: 4242,
	}
	require.NoError(t, svc.CreateSubagentCall(t.Context(), call))
	return backgroundFixture{svc: svc, conn: conn, parent: parent, call: call, handle: sub.Handle}
}

func (f backgroundFixture) claim(t *testing.T, ids ...string) []string {
	t.Helper()
	tx, err := f.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	won, err := f.svc.ClaimSubagentNotices(t.Context(), tx, ids, time.UnixMilli(1000))
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return won
}

func TestBackgroundSubagentCallStoresItsState(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)

	got, err := f.svc.GetSubagentCall(t.Context(), f.call.ID)
	require.NoError(t, err)
	require.True(t, got.Background)
	require.Equal(t, session.SubagentCallRunning, got.State)
	require.Equal(t, "inst-a", got.InstanceID)
	require.EqualValues(t, 4242, got.Pid)
	require.Zero(t, got.FinishedAt)
}

func TestForegroundSubagentCallHasNoBackgroundState(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)
	call := session.SubagentCall{ID: "msg-2$$call-2", SessionID: f.call.SessionID, Kind: session.SubagentCallResume}
	require.NoError(t, f.svc.CreateSubagentCall(t.Context(), call))

	got, err := f.svc.GetSubagentCall(t.Context(), call.ID)
	require.NoError(t, err)
	require.False(t, got.Background)
	require.Empty(t, got.State)
}

func TestEndBackgroundSubagentCallOnlyWinsForItsInstance(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)

	won, err := f.svc.EndBackgroundSubagentCall(t.Context(), f.call.ID, "inst-b", session.SubagentCallInterrupted, "interrupted")
	require.NoError(t, err)
	require.False(t, won)

	won, err = f.svc.EndBackgroundSubagentCall(t.Context(), f.call.ID, "inst-a", session.SubagentCallCompleted, "done")
	require.NoError(t, err)
	require.True(t, won)

	won, err = f.svc.EndBackgroundSubagentCall(t.Context(), f.call.ID, "inst-a", session.SubagentCallFailed, "again")
	require.NoError(t, err)
	require.False(t, won, "a finished call can't end twice")

	got, err := f.svc.GetSubagentCall(t.Context(), f.call.ID)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallCompleted, got.State)
	require.Equal(t, "done", got.Result)
	require.NotZero(t, got.FinishedAt)
}

func TestClaimSubagentNoticesDeliversOnce(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)

	require.Empty(t, f.claim(t, f.call.ID), "a running call has no notice to claim")

	_, err := f.svc.EndBackgroundSubagentCall(t.Context(), f.call.ID, "inst-a", session.SubagentCallCompleted, "done")
	require.NoError(t, err)
	require.Equal(t, []string{f.call.ID}, f.claim(t, f.call.ID, "unknown"))
	require.Empty(t, f.claim(t, f.call.ID))

	got, err := f.svc.GetSubagentCall(t.Context(), f.call.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, got.NotifiedAt, "Unix seconds, like the table's other times")
}

func TestClaimSubagentNoticesRolledBackLeavesItUndelivered(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)
	_, err := f.svc.EndBackgroundSubagentCall(t.Context(), f.call.ID, "inst-a", session.SubagentCallCompleted, "done")
	require.NoError(t, err)

	tx, err := f.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	won, err := f.svc.ClaimSubagentNotices(t.Context(), tx, []string{f.call.ID}, time.UnixMilli(1000))
	require.NoError(t, err)
	require.Len(t, won, 1)
	require.NoError(t, tx.Rollback())

	require.Equal(t, []string{f.call.ID}, f.claim(t, f.call.ID))
}

func TestListPendingBackgroundCalls(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)

	got, err := f.svc.ListPendingBackgroundCalls(t.Context())
	require.NoError(t, err)
	require.Equal(t, []session.BackgroundCall{{
		ID: f.call.ID, SessionID: f.call.SessionID, ParentSessionID: f.parent.ID, Handle: f.handle,
		AgentType: "fixer", Description: "child", State: session.SubagentCallRunning, InstanceID: "inst-a", Pid: 4242,
	}}, got)

	_, err = f.svc.EndBackgroundSubagentCall(t.Context(), f.call.ID, "inst-a", session.SubagentCallCompleted, "done")
	require.NoError(t, err)
	f.claim(t, f.call.ID)
	got, err = f.svc.ListPendingBackgroundCalls(t.Context())
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestTakingOverABackgroundCallMovesOnlyARunningRowFromItsOwner(t *testing.T) {
	t.Parallel()
	to := session.SubagentCall{InstanceID: "inst-b", Pid: 7, InstanceStartToken: 9}
	tests := map[string]struct {
		from  string
		ended bool
		want  bool
	}{
		"from its owner":         {from: "inst-a", want: true},
		"from another instance":  {from: "inst-c", want: false},
		"after the call has run": {from: "inst-a", ended: true, want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newBackgroundFixture(t)
			if tc.ended {
				_, err := f.svc.EndBackgroundSubagentCall(t.Context(), f.call.ID, "inst-a", session.SubagentCallCompleted, "done")
				require.NoError(t, err)
			}

			won, err := f.svc.TakeOverBackgroundSubagentCall(t.Context(), f.call.ID, tc.from, to)

			require.NoError(t, err)
			require.Equal(t, tc.want, won)
			got, err := f.svc.GetSubagentCall(t.Context(), f.call.ID)
			require.NoError(t, err)
			if !tc.want {
				require.Equal(t, "inst-a", got.InstanceID)
				return
			}
			require.Equal(t, "inst-b", got.InstanceID)
			require.Equal(t, 7, got.Pid)
			require.EqualValues(t, 9, got.InstanceStartToken)
		})
	}
}
