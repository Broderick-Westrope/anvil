package apiserver_test

import (
	"os"
	"runtime"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestAncestorsStartWithTheParentProcess(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process lineage is read only on macOS and Linux")
	}

	got := apiserver.Ancestors(os.Getpid())

	require.NotEmpty(t, got)
	require.Equal(t, os.Getppid(), got[0])
	require.NotContains(t, got, os.Getpid())
}
