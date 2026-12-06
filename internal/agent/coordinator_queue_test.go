package agent_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func TestCoordinatorHandsBackAQueuedPromptsRawInputForEditing(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "done"})

	release, err := f.Coordinator.Hold(f.Context, []string{sessionID})
	require.NoError(t, err)
	input := agent.QueuedInput{
		Text:        "/review the diff",
		Attachments: []message.Attachment{{FileName: "notes.txt", MimeType: "text/plain", Content: []byte("hi")}},
		Skills:      []string{"go-style"},
	}
	_, err = f.Coordinator.RunInput(f.Context, sessionID, "<skill>rendered</skill> review the diff", input)
	require.NoError(t, err)
	items := f.Coordinator.QueuedItems(sessionID)
	require.Len(t, items, 1)
	require.Equal(t, input, items[0].Input)
	require.Equal(t, 1, f.Coordinator.QueuedPromptsTotal())

	got, err := f.Coordinator.EditQueued(sessionID, items[0].ID)
	require.NoError(t, err)
	require.Equal(t, input, got)
	require.True(t, f.Coordinator.QueuePaused(sessionID))
	release()

	f.Coordinator.EndQueueEdit(sessionID)
	require.False(t, f.Coordinator.QueuePaused(sessionID))
	require.Empty(t, f.Coordinator.QueuedItems(sessionID))
	require.Never(t, func() bool { return len(f.Provider.Requests()) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
}

func TestCoordinatorQueueDialogHoldsQueuedPromptsUntilClosed(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "done"})

	release, err := f.Coordinator.Hold(f.Context, []string{sessionID})
	require.NoError(t, err)
	_, err = f.Coordinator.Run(f.Context, sessionID, "hello")
	require.NoError(t, err)
	f.Coordinator.SetQueueDialogOpen(sessionID, true)
	release()
	require.Len(t, f.Coordinator.QueuedItems(sessionID), 1)
	require.Empty(t, f.Provider.Requests())

	f.Coordinator.SetQueueDialogOpen(sessionID, false)
	require.Eventually(t, func() bool {
		return len(f.Coordinator.QueuedItems(sessionID)) == 0 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 5*time.Second, 10*time.Millisecond)
	require.NotEmpty(t, f.Provider.Requests())
}

func TestCoordinatorMovesAndRemovesQueuedPrompts(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)

	release, err := f.Coordinator.Hold(f.Context, []string{sessionID})
	require.NoError(t, err)
	defer release()
	for _, prompt := range []string{"one", "two", "three"} {
		_, err := f.Coordinator.Run(f.Context, sessionID, prompt)
		require.NoError(t, err)
	}
	items := f.Coordinator.QueuedItems(sessionID)
	require.NoError(t, f.Coordinator.MoveQueued(sessionID, items[2].ID, -1))
	_, err = f.Coordinator.RemoveQueued(sessionID, items[0].ID)
	require.NoError(t, err)
	require.Equal(t, []string{"three", "two"}, promptTexts(f.Coordinator.QueuedItems(sessionID)))
	_, err = f.Coordinator.RemoveQueued(sessionID, items[0].ID)
	require.ErrorIs(t, err, agent.ErrNotQueued)
	f.Coordinator.ClearQueue(sessionID)
}

func TestCoordinatorEndsAnEditWhoseSendIsRefused(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)

	release, err := f.Coordinator.Hold(f.Context, []string{sessionID})
	require.NoError(t, err)
	_, err = f.Coordinator.Run(f.Context, sessionID, "one")
	require.NoError(t, err)
	items := f.Coordinator.QueuedItems(sessionID)
	_, err = f.Coordinator.EditQueued(sessionID, items[0].ID)
	require.NoError(t, err)
	release()

	_, err = f.Coordinator.RunInput(f.Context, sessionID, "", agent.QueuedInput{EndsEdit: true})
	require.ErrorIs(t, err, agent.ErrEmptyPrompt)
	require.False(t, f.Coordinator.QueuePaused(sessionID))
}

func TestCoordinatorForgetsADeletedSessionsQueue(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)

	f.Coordinator.SetQueuePaused(sessionID, true)
	f.Coordinator.SetQueueDialogOpen(sessionID, true)
	_, err := f.Coordinator.Run(f.Context, sessionID, "one")
	require.NoError(t, err)
	require.NoError(t, f.Workspace.DeleteSession(f.Context, sessionID))
	require.Zero(t, f.Coordinator.QueuedPromptsTotal())
	require.False(t, f.Coordinator.QueuePaused(sessionID))
}

// promptTexts lists the text of queued items.
func promptTexts(items []agent.QueuedItem) []string {
	var texts []string
	for _, item := range items {
		texts = append(texts, item.Input.Text)
	}
	return texts
}
