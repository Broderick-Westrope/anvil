package apiserver_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAttachedFileTracker(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()
	sess, err := w.CreateSession(ctx, "files")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "a.go")

	require.True(t, w.FileTrackerLastReadTime(ctx, sess.ID, path).IsZero())
	w.FileTrackerRecordRead(ctx, sess.ID, path)

	got := w.FileTrackerLastReadTime(ctx, sess.ID, path)
	want := h.f.Workspace.FileTrackerLastReadTime(ctx, sess.ID, path)
	require.False(t, got.IsZero())
	require.Equal(t, want.UnixMilli(), got.UnixMilli())
	files, err := w.FileTrackerListReadFiles(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, []string{path}, files)
}
