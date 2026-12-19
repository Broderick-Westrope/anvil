package hosts_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

func TestCheckDirPassesTheSameDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	id, err := hosts.DirID(dir)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.NotEmpty(t, id, "Windows has no directory identity, since hosts don't run there")
	}

	require.NoError(t, hosts.CheckDir(dir, id))
}

func TestCheckDirRefusesARemovedDirectory(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "wt")
	require.NoError(t, os.Mkdir(dir, 0o700))
	id, err := hosts.DirID(dir)
	require.NoError(t, err)
	require.NoError(t, os.Remove(dir))

	require.ErrorIs(t, hosts.CheckDir(dir, id), hosts.ErrDirGone)
}

func TestCheckDirRefusesAReplacedDirectory(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("hosts don't run on Windows")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "wt")
	require.NoError(t, os.Mkdir(dir, 0o700))
	id, err := hosts.DirID(dir)
	require.NoError(t, err)
	require.NoError(t, os.Rename(dir, filepath.Join(parent, "old")))
	require.NoError(t, os.Mkdir(dir, 0o700))

	err = hosts.CheckDir(dir, id)

	require.ErrorIs(t, err, hosts.ErrDirGone)
	require.ErrorContains(t, err, dir)
}

func TestCheckDirWithNoIDChecksOnlyThatItExists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, hosts.CheckDir(dir, ""))
	require.ErrorIs(t, hosts.CheckDir(filepath.Join(dir, "missing"), ""), hosts.ErrDirGone)
}

func TestCheckDirIsUnsureWhenItCannotStatTheDirectory(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a parent directory the test can't search")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "wt")
	require.NoError(t, os.Mkdir(dir, 0o700))
	id, err := hosts.DirID(dir)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(parent, 0o000))
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })

	err = hosts.CheckDir(dir, id)

	require.ErrorIs(t, err, fs.ErrPermission)
	require.NotErrorIs(t, err, hosts.ErrDirGone)
}

func TestDirGuardIgnoresAStatErrorItCannotJudge(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a parent directory the test can't search")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "wt")
	require.NoError(t, os.Mkdir(dir, 0o700))
	id, err := hosts.DirID(dir)
	require.NoError(t, err)
	check, gone := hosts.DirGuard(dir, id)
	require.NoError(t, os.Chmod(parent, 0o000))
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })

	require.NoError(t, check())
	select {
	case <-gone:
		t.Fatal("an unreadable parent isn't a removed directory")
	default:
	}
}

func TestDirGuardSignalsARemovedDirectory(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "wt")
	require.NoError(t, os.Mkdir(dir, 0o700))
	id, err := hosts.DirID(dir)
	require.NoError(t, err)
	check, gone := hosts.DirGuard(dir, id)
	require.NoError(t, check())
	select {
	case <-gone:
		t.Fatal("a directory still there doesn't signal gone")
	default:
	}
	require.NoError(t, os.Remove(dir))

	require.ErrorIs(t, check(), hosts.ErrDirGone)
	require.ErrorIs(t, check(), hosts.ErrDirGone)
	select {
	case <-gone:
	default:
		t.Fatal("a removed directory signals gone")
	}
}
