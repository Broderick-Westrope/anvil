package version_test

import (
	"os"
	"path/filepath"
	"runtime"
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

func TestAPinnedBuildIDIsTheFileAsItWasWhenPinned(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("windows can't replace an open file")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "anvil")
	require.NoError(t, os.WriteFile(path, []byte("old build"), 0o700))
	want, err := version.FileBuildID(path)
	require.NoError(t, err)

	pinned := version.PinBuildID(path)
	replacement := filepath.Join(dir, "anvil.new")
	require.NoError(t, os.WriteFile(replacement, []byte("new build"), 0o700))
	require.NoError(t, os.Rename(replacement, path))
	require.NoError(t, os.Remove(path), "an install may even delete the old file")

	require.Equal(t, want, pinned())
}

func TestAPinnedBuildIDOfAMissingFileIsUnknown(t *testing.T) {
	t.Parallel()

	require.Equal(t, "unknown", version.PinBuildID(filepath.Join(t.TempDir(), "gone"))())
}
