//go:build darwin && cgo

package lineage_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/lineage"
	"github.com/stretchr/testify/require"
)

func TestExecutableIsTheResolvedPathOfTheProcess(t *testing.T) {
	t.Parallel()
	want, err := os.Executable()
	require.NoError(t, err)
	want, err = filepath.EvalSymlinks(want)
	require.NoError(t, err)

	got, err := lineage.Executable(os.Getpid())

	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestExecutableOfNoProcessFails(t *testing.T) {
	t.Parallel()
	_, err := lineage.Executable(-1)
	require.Error(t, err)
}
