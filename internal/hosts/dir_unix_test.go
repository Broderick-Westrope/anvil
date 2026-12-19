//go:build !windows

package hosts_test

import (
	"os"
	"strconv"
	"syscall"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

func TestDirIDIsTheInodeAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	info, err := os.Stat(dir)
	require.NoError(t, err)
	st, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)

	id, err := hosts.DirID(dir)

	require.NoError(t, err)
	require.Equal(t, strconv.FormatUint(st.Ino, 10), id, "a remount changes the device, not the directory")
}
