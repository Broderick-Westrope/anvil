package jobstore_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/testutil/dbtest"
)

func newRunnerQueries(t *testing.T) *db.Queries {
	t.Helper()
	dataDir := dbtest.DataDir(t)
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	return db.New(conn)
}

// liveOther is another running process, as another Anvil instance would be:
// this test's parent, with its real start token.
func liveOther(t *testing.T) jobstore.Runner {
	t.Helper()
	pid := os.Getppid()
	token, _ := jobstore.StartToken(pid)
	return jobstore.Runner{InstanceID: "other", PID: pid, StartToken: token}
}

func self(instanceID string) jobstore.Runner {
	return jobstore.Runner{InstanceID: instanceID, PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
}

// exitedPID runs a process to completion and returns its pid.
func exitedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	require.NoError(t, cmd.Run())
	return cmd.Process.Pid
}

func TestClaimIsRefusedWhileAnotherLiveProcessHoldsTheSession(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)
	holder := liveOther(t)
	_, ok, err := jobstore.NewSessionRunners(q, holder).Claim(t.Context(), "s1")
	require.NoError(t, err)
	require.True(t, ok)

	got, ok, err := jobstore.NewSessionRunners(q, self("me")).Claim(t.Context(), "s1")
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, holder, got)
}

func TestClaimTakesOverASessionWhoseHolderExited(t *testing.T) {
	t.Parallel()
	tests := map[string]func(t *testing.T) jobstore.Runner{
		"exited pid": func(t *testing.T) jobstore.Runner {
			return jobstore.Runner{InstanceID: "gone", PID: exitedPID(t)}
		},
		"reused pid": func(t *testing.T) jobstore.Runner {
			other := liveOther(t)
			if other.StartToken == 0 {
				t.Skip("without start tokens a running pid counts as its instance")
			}
			other.StartToken++
			return other
		},
		"own pid under another instance": func(*testing.T) jobstore.Runner {
			return self("before-reload")
		},
	}
	for name, holder := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newRunnerQueries(t)
			_, ok, err := jobstore.NewSessionRunners(q, holder(t)).Claim(t.Context(), "s1")
			require.NoError(t, err)
			require.True(t, ok)

			me := self("me")
			got, ok, err := jobstore.NewSessionRunners(q, me).Claim(t.Context(), "s1")
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, me, got)

			row, err := q.GetSessionRunner(t.Context(), "s1")
			require.NoError(t, err)
			require.Equal(t, me, jobstore.Runner{InstanceID: row.InstanceID, PID: int(row.Pid), StartToken: row.StartToken})
		})
	}
}

func TestClaimKeepsAClaimThisProcessHolds(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)
	runners := jobstore.NewSessionRunners(q, liveOther(t))
	_, ok, err := runners.Claim(t.Context(), "s1")
	require.NoError(t, err)
	require.True(t, ok)

	_, ok, err = runners.Claim(t.Context(), "s1")
	require.NoError(t, err)
	require.True(t, ok)
}

func TestReleaseFreesTheSessionForAnotherProcess(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)
	holder := jobstore.NewSessionRunners(q, liveOther(t))
	_, ok, err := holder.Claim(t.Context(), "s1")
	require.NoError(t, err)
	require.True(t, ok)

	require.NoError(t, holder.Release(t.Context(), "s1"))

	_, ok, err = jobstore.NewSessionRunners(q, self("me")).Claim(t.Context(), "s1")
	require.NoError(t, err)
	require.True(t, ok)
}

func TestReleaseLeavesAnotherProcessesClaim(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)
	holder := liveOther(t)
	_, ok, err := jobstore.NewSessionRunners(q, holder).Claim(t.Context(), "s1")
	require.NoError(t, err)
	require.True(t, ok)

	me := jobstore.NewSessionRunners(q, self("me"))
	require.NoError(t, me.Release(t.Context(), "s1"))

	got, ok, err := me.Claim(t.Context(), "s1")
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, holder, got)
}

func TestHeldListsTheSessionsThisInstanceClaims(t *testing.T) {
	t.Parallel()
	q := newRunnerQueries(t)
	mine := jobstore.NewSessionRunners(q, self("me"))
	for _, id := range []string{"s2", "s1"} {
		_, ok, err := mine.Claim(t.Context(), id)
		require.NoError(t, err)
		require.True(t, ok)
	}
	_, ok, err := jobstore.NewSessionRunners(q, liveOther(t)).Claim(t.Context(), "s3")
	require.NoError(t, err)
	require.True(t, ok)

	held, err := mine.Held(t.Context())

	require.NoError(t, err)
	require.Equal(t, []string{"s1", "s2"}, held)
}
