package version

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func countingWatch(t *testing.T, path string) (*FileWatch, *int) {
	t.Helper()
	w := NewFileWatch(path)
	hashes := 0
	hash := w.hash
	w.hash = func(path string) (string, error) {
		hashes++
		return hash(path)
	}
	return w, &hashes
}

func TestAFileWatchHashesOnlyWhenTheFileChanges(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "anvil")
	require.NoError(t, os.WriteFile(path, []byte("build one"), 0o700))
	w, hashes := countingWatch(t, path)

	first, err := w.BuildID()
	require.NoError(t, err)
	again, err := w.BuildID()
	require.NoError(t, err)

	require.Equal(t, first, again)
	require.Equal(t, 1, *hashes, "an unchanged file isn't hashed again")
}

func TestAFileWatchHashesAReplacedFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a file's identity is read only on Unix, where hosts watch for installs")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "anvil")
	require.NoError(t, os.WriteFile(path, []byte("build one"), 0o700))
	w, hashes := countingWatch(t, path)
	first, err := w.BuildID()
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)

	replacement := filepath.Join(dir, "anvil.new")
	require.NoError(t, os.WriteFile(replacement, []byte("build two"), 0o700))
	require.NoError(t, os.Chtimes(replacement, info.ModTime(), info.ModTime()))
	require.NoError(t, os.Rename(replacement, path))
	// A filesystem with coarse change times can give the replacement the
	// same one, so only the file's identity tells them apart.
	w.lastC = changeTime(path)
	second, err := w.BuildID()

	require.NoError(t, err)
	require.NotEqual(t, first, second)
	require.Equal(t, 2, *hashes)
}

func TestAFileWatchHashesAFileRewrittenInPlace(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "anvil")
	require.NoError(t, os.WriteFile(path, []byte("build one"), 0o700))
	w, _ := countingWatch(t, path)
	first, err := w.BuildID()
	require.NoError(t, err)

	time.Sleep(10 * time.Millisecond)
	require.NoError(t, os.WriteFile(path, []byte("build two"), 0o700))
	second, err := w.BuildID()

	require.NoError(t, err)
	require.NotEqual(t, first, second)
}

func TestAFileWatchHashesAFileRewrittenInPlaceWithItsSizeAndTime(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows reports no change time")
	}
	path := filepath.Join(t.TempDir(), "anvil")
	require.NoError(t, os.WriteFile(path, []byte("build one"), 0o700))
	w, hashes := countingWatch(t, path)
	first, err := w.BuildID()
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)

	time.Sleep(10 * time.Millisecond)
	require.NoError(t, os.WriteFile(path, []byte("build two"), 0o700))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
	second, err := w.BuildID()

	require.NoError(t, err)
	require.NotEqual(t, first, second)
	require.Equal(t, 2, *hashes)
}

func TestAFileWatchOfAMissingFileFails(t *testing.T) {
	t.Parallel()
	_, err := NewFileWatch(filepath.Join(t.TempDir(), "gone")).BuildID()
	require.ErrorIs(t, err, os.ErrNotExist)
}
