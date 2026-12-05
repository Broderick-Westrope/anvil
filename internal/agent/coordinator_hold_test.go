package agent_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func newParent(t *testing.T, f *branchfixture.Fixture) string {
	t.Helper()
	s, err := f.Workspace.CreateSession(f.Context, "parent")
	require.NoError(t, err)
	// A custom title stops the background title request, which would
	// otherwise reach the scripted provider at an unpredictable time.
	require.NoError(t, f.Sessions.Rename(f.Context, s.ID, "parent", true))
	return s.ID
}

func TestCoordinatorHoldQueuesRunUntilRelease(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "done"})

	release, err := f.Coordinator.Hold(f.Context, []string{sessionID})
	require.NoError(t, err)
	result, err := f.Coordinator.Run(f.Context, sessionID, "hello")
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, []string{"hello"}, f.Coordinator.QueuedPromptsList(sessionID))
	require.Empty(t, f.Provider.Requests())

	release()
	require.Eventually(t, func() bool {
		return len(f.Coordinator.QueuedPromptsList(sessionID)) == 0 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 5*time.Second, 10*time.Millisecond)
	require.NotEmpty(t, f.Provider.Requests())
}
