package workspace_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

// Not parallel: branchfixture sets environment variables.
func TestDeletingASessionForgetsItsQueue(t *testing.T) {
	f := branchfixture.New(t)
	sess, err := f.Workspace.CreateSession(f.Context, "doomed")
	require.NoError(t, err)

	release, err := f.Coordinator.Hold(f.Context, []string{sess.ID})
	require.NoError(t, err)
	defer release()
	_, err = f.Coordinator.Run(f.Context, sess.ID, "one")
	require.NoError(t, err)
	require.Equal(t, 1, f.Workspace.AgentQueuedPromptsTotal())

	require.NoError(t, f.Workspace.DeleteSession(f.Context, sess.ID))
	require.Zero(t, f.Workspace.AgentQueuedPromptsTotal())
}
