package apiserver

import (
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func TestAHostGivesAClient10SecondsToSendItsHeaders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	l, err := New(f.Context, f.Workspace, "test-build").ListenHost(t.TempDir(), HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.StopServing() })

	require.Equal(t, 10*time.Second, l.srv.ReadHeaderTimeout)
}

func TestAHostRewritesItsLiveSessionsAtMostEveryQuarterSecond(t *testing.T) {
	t.Parallel()
	require.Equal(t, 250*time.Millisecond, endpointDebounce)
}
