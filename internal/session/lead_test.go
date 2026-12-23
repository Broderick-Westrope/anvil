package session_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func newLeadTestService(t *testing.T) (session.Service, *sql.DB) {
	t.Helper()
	dataDir := t.TempDir()
	t.Cleanup(func() {
		require.NoError(t, db.Release(dataDir))
		db.ResetPool()
	})
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	return session.NewService(db.New(conn), conn), conn
}

// newLead stores a lead under chief in a new child session.
func newLead(t *testing.T, sessions session.Service, chiefID, callID string, lead session.Lead) session.Session {
	t.Helper()
	child, err := sessions.CreateTaskSession(t.Context(), callID, chiefID, "Fix the leak")
	require.NoError(t, err)
	lead.ChiefSessionID = chiefID
	_, err = sessions.CreateLeadSubagent(t.Context(), session.Subagent{
		SessionID: child.ID, ParentSessionID: chiefID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, lead, session.SubagentCall{ID: child.ID + "-start", SessionID: child.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	return child
}

func TestCreateChiefSessionMarksIt(t *testing.T) {
	sessions, _ := newLeadTestService(t)
	ctx := t.Context()

	chief, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)
	require.Equal(t, "/work", chief.WorkingDir)
	id, err := sessions.ChiefSessionID(ctx)
	require.NoError(t, err)
	require.Equal(t, chief.ID, id)
	got, err := sessions.Get(ctx, chief.ID)
	require.NoError(t, err)
	require.True(t, got.TitleIsCustom, "the first reply mustn't retitle the chief")
}

func TestCreateLeadSubagentStoresAllOrNothing(t *testing.T) {
	sessions, conn := newLeadTestService(t)
	ctx := t.Context()
	chief, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)
	sub := func(id, handle string) session.Subagent {
		child, err := sessions.CreateTaskSession(ctx, id, chief.ID, handle)
		require.NoError(t, err)
		return session.Subagent{
			SessionID: child.ID, ParentSessionID: chief.ID, Handle: handle,
			Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 2,
		}
	}

	firstCall := func(sub session.Subagent) session.SubagentCall {
		return session.SubagentCall{ID: sub.SessionID, SessionID: sub.SessionID, Kind: session.SubagentCallNew}
	}

	ok := sub("call-1", "fix-the-leak")
	created, err := sessions.CreateLeadSubagent(ctx, ok, session.Lead{ChiefSessionID: chief.ID, Command: "grill"}, firstCall(ok))
	require.NoError(t, err)
	require.Equal(t, "fix-the-leak", created.Handle)
	lead, found, err := sessions.GetLead(ctx, ok.SessionID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "grill", lead.Command)
	_, err = sessions.GetSubagentCall(ctx, ok.SessionID)
	require.NoError(t, err, "the first call was stored with the lead")

	tests := map[string]func(t *testing.T, sub session.Subagent){
		"the lead row fails": func(t *testing.T, sub session.Subagent) {
			_, err := conn.ExecContext(ctx, `INSERT INTO leads (session_id, chief_session_id, created_at) VALUES (?, ?, 1)`, sub.SessionID, chief.ID)
			require.NoError(t, err)
		},
		"the call row fails": func(t *testing.T, sub session.Subagent) {
			require.NoError(t, sessions.CreateSubagentCall(ctx, firstCall(sub)))
		},
	}
	n := 1
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			n++
			failing := sub(fmt.Sprintf("call-%d", n), fmt.Sprintf("build-plan-%d", n))
			setup(t, failing)

			_, err := sessions.CreateLeadSubagent(ctx, failing, session.Lead{ChiefSessionID: chief.ID}, firstCall(failing))

			require.ErrorContains(t, err, "lead "+failing.SessionID)
			_, err = sessions.GetSubagentByHandle(ctx, chief.ID, failing.Handle)
			require.ErrorIs(t, err, sql.ErrNoRows, "the subagent rolled back with the rest")
		})
	}
}

func TestCreateChiefSessionRefusedWhileTheOldChiefHasOpenLeads(t *testing.T) {
	sessions, conn := newLeadTestService(t)
	ctx := t.Context()

	old, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)
	lead := newLead(t, sessions, old.ID, "call-1", session.Lead{})

	_, err = sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.ErrorIs(t, err, session.ErrChiefHasOpenLeads)
	id, err := sessions.ChiefSessionID(ctx)
	require.NoError(t, err)
	require.Equal(t, old.ID, id, "the mark stays")
	all, err := sessions.List(ctx, "")
	require.NoError(t, err)
	require.Len(t, all, 1, "no session was created")

	closeLead(t, conn, lead.ID, time.Unix(30, 0))
	fresh, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)
	id, err = sessions.ChiefSessionID(ctx)
	require.NoError(t, err)
	require.Equal(t, fresh.ID, id)
}

func TestDeleteRefusesTheChiefAndOpenLeads(t *testing.T) {
	sessions, conn := newLeadTestService(t)
	ctx := t.Context()

	chief, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)
	open := newLead(t, sessions, chief.ID, "call-1", session.Lead{})
	closed := newLead(t, sessions, chief.ID, "call-2", session.Lead{})
	closeLead(t, conn, closed.ID, time.Unix(30, 0))

	require.ErrorIs(t, sessions.Delete(ctx, chief.ID), session.ErrDeleteChief)
	require.ErrorIs(t, sessions.Delete(ctx, open.ID), session.ErrDeleteOpenLead)
	_, err = sessions.Get(ctx, chief.ID)
	require.NoError(t, err, "the chief is still there")
	_, err = sessions.Get(ctx, open.ID)
	require.NoError(t, err, "the open lead is still there")

	require.NoError(t, sessions.Delete(ctx, closed.ID))
}

func TestGetLeadAndMarkViewed(t *testing.T) {
	sessions, _ := newLeadTestService(t)
	ctx := t.Context()

	chief, err := sessions.Create(ctx, "chief", "/tmp")
	require.NoError(t, err)
	want := session.Lead{
		Label: "Close the memory leak in the parser", Command: "grill", Arguments: "plans/x.md", Location: "/c/grill/COMMAND.md", Interactive: true, CreatedAt: 20,
	}
	lead := newLead(t, sessions, chief.ID, "call-1", want)
	require.NoError(t, sessions.MarkLeadViewed(ctx, lead.ID, time.Unix(40, 0)))

	got, ok, err := sessions.GetLead(ctx, lead.ID)
	require.NoError(t, err)
	require.True(t, ok)
	want.SessionID = lead.ID
	want.ChiefSessionID = chief.ID
	want.ViewedAt = 40_000
	require.Equal(t, want, got)

	_, ok, err = sessions.GetLead(ctx, chief.ID)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestRefuseChiefWriteRefusesOnlyTheChiefWithoutTheLease(t *testing.T) {
	sessions, _ := newLeadTestService(t)
	ctx := t.Context()
	chief, err := sessions.CreateChiefSession(ctx, "Chief of staff", "/work")
	require.NoError(t, err)
	other, err := sessions.Create(ctx, "other", "/work")
	require.NoError(t, err)
	tests := map[string]struct {
		holdsLease bool
		sessionID  string
		want       error
	}{
		"the chief, from the chief window": {holdsLease: true, sessionID: chief.ID},
		"the chief, from another window":   {sessionID: chief.ID, want: session.ErrChiefReadOnly},
		"another session":                  {sessionID: other.ID},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := session.RefuseChiefWrite(ctx, sessions, tt.holdsLease, tt.sessionID)
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.want)
		})
	}
}

func TestSetWorkingDirMovesTheSession(t *testing.T) {
	sessions, _ := newLeadTestService(t)
	ctx := t.Context()
	sess, err := sessions.Create(ctx, "work", "/old")
	require.NoError(t, err)

	moved, err := sessions.SetWorkingDir(ctx, sess.ID, "/new")
	require.NoError(t, err)
	require.Equal(t, "/new", moved.WorkingDir)
	stored, err := sessions.Get(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, "/new", stored.WorkingDir)

	_, err = sessions.SetWorkingDir(ctx, "missing", "/new")
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.ErrorContains(t, err, "move session missing to /new")
}

func TestALeadKeepsWhatTheUserAsked(t *testing.T) {
	sessions, _ := newLeadTestService(t)
	ctx := t.Context()
	chief, err := sessions.Create(ctx, "chief", "/tmp")
	require.NoError(t, err)
	asked := &session.LeadAsked{
		Kind: session.LeadAskedAnswer, Question: "Point ferry at v0.1.1?", Text: "Yes",
		At: 1_700_000_000_000, ChiefMessageID: "msg-7", Via: "tidepool-sync",
	}
	withAsked := newLead(t, sessions, chief.ID, "call-1", session.Lead{Asked: asked})
	without := newLead(t, sessions, chief.ID, "call-2", session.Lead{})

	got, _, err := sessions.GetLead(ctx, withAsked.ID)
	require.NoError(t, err)
	require.Equal(t, asked, got.Asked)
	got, _, err = sessions.GetLead(ctx, without.ID)
	require.NoError(t, err)
	require.Nil(t, got.Asked, "no asked is stored as none")

	listed, err := sessions.ChiefLeads(ctx, chief.ID, false)
	require.NoError(t, err)
	require.Len(t, listed, 2)
	require.Equal(t, asked, listed[0].Asked)
	require.Nil(t, listed[1].Asked)
}

func TestAStrayInheritedAskedReadsAsTheKindItCameFrom(t *testing.T) {
	tests := map[string]struct {
		stored string
		want   *session.LeadAsked
	}{
		"with a question": {
			stored: `{"kind":"inherited","text":"Yes","question":"Point ferry at v0.1.1?","at":5,"via":"tidepool-sync"}`,
			want:   &session.LeadAsked{Kind: session.LeadAskedAnswer, Text: "Yes", Question: "Point ferry at v0.1.1?", At: 5, Via: "tidepool-sync"},
		},
		"without one": {
			stored: `{"kind":"inherited","text":"Ship ferry","at":5,"via":"tidepool-sync"}`,
			want:   &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: "Ship ferry", At: 5, Via: "tidepool-sync"},
		},
		"a kind it doesn't know": {
			stored: `{"kind":"guessed","text":"Ship ferry","at":5}`,
			want:   &session.LeadAsked{Kind: "guessed", Text: "Ship ferry", At: 5},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			sessions, conn := newLeadTestService(t)
			ctx := t.Context()
			chief, err := sessions.Create(ctx, "chief", "/tmp")
			require.NoError(t, err)
			lead := newLead(t, sessions, chief.ID, "call-1", session.Lead{})
			_, err = conn.ExecContext(ctx, "UPDATE leads SET asked = ? WHERE session_id = ?", tc.stored, lead.ID)
			require.NoError(t, err)

			got, _, err := sessions.GetLead(ctx, lead.ID)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Asked)
			listed, err := sessions.ChiefLeads(ctx, chief.ID, false)
			require.NoError(t, err)
			require.Equal(t, tc.want, listed[0].Asked)
		})
	}
}
