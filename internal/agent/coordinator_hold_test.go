package agent_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func TestCoordinatorHoldQueuesRunUntilRelease(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "done"})

	release, err := f.Coordinator.Hold(f.Context, []string{sessionID})
	require.NoError(t, err)
	result, err := f.Coordinator.Run(f.Context, sessionID, "hello")
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, []string{"hello"}, promptTexts(f.Coordinator.QueuedItems(sessionID)))
	require.Empty(t, f.Provider.Requests())

	release()
	require.Eventually(t, func() bool {
		return len(promptTexts(f.Coordinator.QueuedItems(sessionID))) == 0 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 5*time.Second, 10*time.Millisecond)
	require.NotEmpty(t, f.Provider.Requests())
}
