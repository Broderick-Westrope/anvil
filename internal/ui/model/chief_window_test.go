package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/stretchr/testify/require"
)

func newChiefWindowFixture(t *testing.T) *reloadFixture {
	t.Helper()
	f := newReloadFixture(t)
	f.ws.chief = "sess-1"
	return f
}

func TestChiefWindowRefusesANewSession(t *testing.T) {
	t.Parallel()
	f := newChiefWindowFixture(t)

	msgs := cmdMsgs(f.u.newSession())
	require.True(t, hasInfo(msgs, chiefWindowOnlyMsg))
	require.Equal(t, "sess-1", f.u.session.ID)
}

func TestChiefWindowRefusesLoadingAnotherSession(t *testing.T) {
	t.Parallel()
	f := newChiefWindowFixture(t)

	msgs := cmdMsgs(f.u.loadSession("other"))
	require.True(t, hasInfo(msgs, chiefWindowOnlyMsg))
	require.Nil(t, f.u.sessionLoad, "no load was started")
}

func TestChiefWindowLoadsTheChiefSession(t *testing.T) {
	t.Parallel()
	f := newChiefWindowFixture(t)

	require.NotNil(t, f.u.loadSession("sess-1"))
	require.NotNil(t, f.u.sessionLoad)
	require.Equal(t, "sess-1", f.u.sessionLoad.sessionID)
}

func TestChiefWindowRefusesSwitchingFromTheSessionsDialog(t *testing.T) {
	t.Parallel()
	f := newChiefWindowFixture(t)

	f.u.dialog.OpenDialog(&stubDialog{id: dialog.SessionsID, action: dialog.ActionSelectSession{Session: session.Session{ID: "other"}}})
	msgs := cmdMsgs(f.u.handleDialogMsg(tea.KeyPressMsg{}))
	require.True(t, hasInfo(msgs, chiefWindowOnlyMsg))
	require.Equal(t, "sess-1", f.u.session.ID)
}

func TestChiefWindowKeepsTheChiefWhenItsSessionIsDeleted(t *testing.T) {
	t.Parallel()
	f := newChiefWindowFixture(t)

	_, cmd := f.u.Update(pubsub.Event[session.Session]{Type: pubsub.DeletedEvent, Payload: session.Session{ID: "sess-1"}})
	require.True(t, hasInfo(cmdMsgs(cmd), chiefWindowOnlyMsg))
	require.NotNil(t, f.u.session)
	require.Equal(t, "sess-1", f.u.session.ID)
}

func TestOrdinaryWindowStillStartsANewSession(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)

	f.u.newSession()
	require.Nil(t, f.u.session)
}
