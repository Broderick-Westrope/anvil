package apiserver

import (
	"os"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/stretchr/testify/require"
)

func TestEditorProcessNames(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"Code Helper (Plu": true, "Code": true, "code": true, "Cursor Helper (P": true, "cursor": true,
		"zsh": false, "anvil": false, "Slack Helper": false, "codex": false, "codesearch": false, "Code Helper": true,
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, want, isEditor(name))
		})
	}
}

func TestAnvilPIDsLeaveOutInstancesWhosePidWasReused(t *testing.T) {
	f := branchfixture.New(t)
	s := New(f.Context, f.Workspace, "test-build")
	q := f.Workspace.App().Queries
	parent := os.Getppid()
	token, ok := jobstore.StartToken(parent)
	if !ok {
		t.Skip("no start tokens on this platform")
	}
	now := time.Now().UnixMilli()
	require.NoError(t, q.UpsertAnvilInstance(f.Context, db.UpsertAnvilInstanceParams{
		ID: "reused", Pid: int64(parent), StartedAt: now, HeartbeatAt: now, StartToken: token + 1,
	}))

	require.NotContains(t, s.anvilPIDs(), parent)

	require.NoError(t, q.UpsertAnvilInstance(f.Context, db.UpsertAnvilInstanceParams{
		ID: "reused", Pid: int64(parent), StartedAt: now, HeartbeatAt: now, StartToken: token,
	}))
	require.Contains(t, s.anvilPIDs(), parent)
}
