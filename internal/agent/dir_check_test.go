package agent_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

var errGone = errors.New("the directory was removed or replaced")

func TestWorkIsRefusedOnceTheDirectoryIsGone(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithCoordinatorOptions(agent.WithDirCheck(func() error { return errGone })))
	sessionID := newParent(t, f)

	_, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "hi", agent.QueuedInput{Text: "hi"})

	require.ErrorIs(t, err, errGone)
}

func TestARunningTurnCantRecreateAGoneDirectory(t *testing.T) {
	var gone atomic.Bool
	check := func() error {
		if gone.Load() {
			return errGone
		}
		return nil
	}
	f := branchfixture.New(t, branchfixture.WithCoordinatorOptions(agent.WithDirCheck(check)))
	sessionID := newParent(t, f)
	made := filepath.Join(f.Config.WorkingDir(), "made")
	started := make(chan struct{})
	release := make(chan struct{})
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "write", ToolInput: fmt.Sprintf(`{"file_path":%q,"content":"x"}`, filepath.Join(made, "new.txt")), Started: started, Release: release},
		branchfixture.Response{Text: "done"},
	)
	go func() {
		<-started
		gone.Store(true)
		close(release)
	}()

	_, err := f.Coordinator.Run(f.Context, sessionID, "write it")

	require.NoError(t, err)
	_, err = os.Stat(made)
	require.ErrorIs(t, err, os.ErrNotExist)
}
