package apiserver_test

import (
	"context"
	"database/sql"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

// attachLive returns a remote workspace that applies h's event stream, so
// its writes return once their effects arrived instead of timing out.
func attachLive(t *testing.T, h *harness) *remote.Workspace {
	t.Helper()
	w := attach(t, h)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go w.Subscribe(tea.NewProgram(nil, tea.WithContext(ctx)))
	return w
}

func TestAttachedSessionWrites(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()
	sess, err := w.CreateSession(ctx, "first")
	require.NoError(t, err)

	require.NoError(t, w.RenameSession(ctx, sess.ID, "renamed", false))
	got, err := w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, "renamed", got.Title)
	require.False(t, got.TitleIsCustom)

	got.Title = "saved"
	saved, err := w.SaveSession(ctx, got)
	require.NoError(t, err)
	require.Equal(t, "saved", saved.Title)
	require.True(t, saved.TitleIsCustom)

	require.NoError(t, w.SetSessionPin(ctx, sess.ID, true, "keep"))
	got, err = w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.True(t, got.Pinned)
	require.Equal(t, "keep", got.PinNote)

	require.NoError(t, w.DeleteSession(ctx, sess.ID))
	_, err = w.GetSession(ctx, sess.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.Empty(t, w.NotCarried())
}
