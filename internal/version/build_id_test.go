package version_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/stretchr/testify/require"
)

func TestFileBuildIDFollowsTheFileOnDisk(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "anvil")
	require.NoError(t, os.WriteFile(path, []byte("old build"), 0o700))
	before, err := version.FileBuildID(path)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("new build"), 0o700))
	after, err := version.FileBuildID(path)
	require.NoError(t, err)

	require.NotEqual(t, before, after)
	require.Len(t, after, 16)
}

func TestFileBuildIDOfTheRunningExecutableIsItsBuildID(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	require.NoError(t, err)

	got, err := version.FileBuildID(exe)

	require.NoError(t, err)
	require.Equal(t, version.BuildID(), got)
}

func TestFileBuildIDOfAMissingFileFails(t *testing.T) {
	t.Parallel()
	_, err := version.FileBuildID(filepath.Join(t.TempDir(), "gone"))
	require.ErrorIs(t, err, os.ErrNotExist)
}
