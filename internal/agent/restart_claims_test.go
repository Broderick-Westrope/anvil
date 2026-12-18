package agent_test

import (
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func claimsFixture(t *testing.T) *branchfixture.Fixture {
	t.Helper()
	return branchfixture.New(t, branchfixture.WithRestarts(restartSelf()), branchfixture.WithRunnerClaims(restartSelf()))
}

// claimed reports whether some process claims sessionID.
func claimed(t *testing.T, f *branchfixture.Fixture, sessionID string) bool {
	t.Helper()
	_, err := f.Queries.GetSessionRunner(f.Context, sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	require.NoError(t, err)
	return true
}

// drainedSession is a session whose turn a drain stopped, leaving a
// marker and a carried prompt.
func drainedSession(t *testing.T, f *branchfixture.Fixture) string {
	t.Helper()
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	started, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{ToolName: "todos", ToolInput: todosInput, Started: started, Release: release})
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "plan it", agent.QueuedInput{Text: "plan it"})
	require.NoError(t, err)
	<-started
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	close(release)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	return sessionID
}

func TestADrainedSessionStaysClaimedUntilItsResume(t *testing.T) {
	f := claimsFixture(t)
	sessionID := drainedSession(t, f)

	row, err := f.Queries.GetSessionRunner(f.Context, sessionID)
	require.NoError(t, err, "nothing else may run the session before its resume")
	require.Equal(t, restartSelf().InstanceID, row.InstanceID, "a live process's claim refuses any other with wrong_host")
	require.Equal(t, int64(os.Getpid()), row.Pid)
}

func TestADrainedSessionIsReleasedOnceItsResumeEnds(t *testing.T) {
	f := claimsFixture(t)
	sessionID := drainedSession(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "continued"}, branchfixture.Response{Text: "carried reply"})

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))

	require.Eventually(t, func() bool { return !claimed(t, f, sessionID) }, 10*time.Second, 5*time.Millisecond)
	require.Len(t, f.Provider.Requests(), 3)
}

func TestAResumeReleasesAClaimItHadNothingToResumeFor(t *testing.T) {
	f := claimsFixture(t)
	sessionID := newParent(t, f)
	_, ok, err := jobstore.NewSessionRunners(f.Queries, restartSelf()).Claim(f.Context, sessionID)
	require.NoError(t, err)
	require.True(t, ok)

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))

	require.False(t, claimed(t, f, sessionID), "a claim carried across the exec with nothing to resume is let go")
}

func TestAnAbandonedRestartReleasesTheSessionsItHeld(t *testing.T) {
	f := claimsFixture(t)
	sessionID := drainedSession(t, f)

	require.NoError(t, f.Coordinator.AbandonRestart(f.Context, "the directory was removed"))

	require.False(t, claimed(t, f, sessionID))
}
