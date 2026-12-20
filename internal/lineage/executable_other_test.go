//go:build !(darwin && cgo)

package lineage_test

import (
	"errors"
	"os"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/lineage"
	"github.com/stretchr/testify/require"
)

func TestExecutableIsUnsupportedWithoutLibproc(t *testing.T) {
	t.Parallel()
	got, err := lineage.Executable(os.Getpid())
	require.ErrorIs(t, err, errors.ErrUnsupported)
	require.Empty(t, got)
}
