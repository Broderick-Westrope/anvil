package model

import (
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/stretchr/testify/require"
)

func promptFor(id string) permission.PermissionRequest {
	return permission.PermissionRequest{ID: id, SessionID: "s-" + id, ToolCallID: "tc-" + id, ToolName: "bash"}
}

func promptOpened(id string) pubsub.Event[permission.PermissionRequest] {
	return pubsub.Event[permission.PermissionRequest]{Type: pubsub.CreatedEvent, Payload: promptFor(id)}
}

func promptAnswered(id string) pubsub.Event[permission.PermissionNotification] {
	return pubsub.Event[permission.PermissionNotification]{Type: pubsub.CreatedEvent, Payload: permission.PermissionNotification{
		ToolCallID: "tc-" + id, RequestID: id, Granted: true,
	}}
}

// promptUIWorkspace takes the dialog's answers and drops them.
type promptUIWorkspace struct{ permissionsUIWorkspace }

func (promptUIWorkspace) PermissionGrant(permission.PermissionRequest)        {}
func (promptUIWorkspace) PermissionDeny(permission.PermissionRequest, string) {}

func newPromptUI(t *testing.T) *UI {
	t.Helper()
	u, ws := newSubagentUI(t)
	u.com.Workspace = promptUIWorkspace{permissionsUIWorkspace{ws}}
	return u
}

// shownPrompt returns the ID of the prompt the dialog shows, or "".
func shownPrompt(u *UI) string {
	d, ok := u.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions)
	if !ok {
		return ""
	}
	return d.RequestID()
}

func TestAPromptOpensTheDialog(t *testing.T) {
	t.Parallel()
	u := newPromptUI(t)

	u.Update(promptOpened("a"))

	require.Equal(t, "a", shownPrompt(u))
}

func TestASecondPromptWaitsUntilTheFirstIsAnswered(t *testing.T) {
	t.Parallel()
	u := newPromptUI(t)

	u.Update(promptOpened("a"))
	u.Update(promptOpened("b"))
	require.Equal(t, "a", shownPrompt(u), "the oldest prompt stays shown")

	u.Update(promptAnswered("a"))
	require.Equal(t, "b", shownPrompt(u))

	u.Update(promptAnswered("b"))
	require.Empty(t, shownPrompt(u))
}

func TestAnsweringAPromptHereShowsTheNext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		u := newPromptUI(t)
		u.Update(promptOpened("a"))
		u.Update(promptOpened("b"))
		// Past the dialog's input grace period.
		time.Sleep(2 * time.Second)

		u.handleDialogMsg(tea.KeyPressMsg{Code: 'a', Text: "a"})

		require.Equal(t, "b", shownPrompt(u))
	})
}

func TestAQueuedPromptAnsweredElsewhereIsNeverShown(t *testing.T) {
	t.Parallel()
	u := newPromptUI(t)
	u.Update(promptOpened("a"))
	u.Update(promptOpened("b"))
	u.Update(promptOpened("c"))

	u.Update(promptAnswered("b"))
	u.Update(promptAnswered("a"))

	require.Equal(t, "c", shownPrompt(u))
}

func TestAPromptReaddressedAwayLeavesTheQueue(t *testing.T) {
	t.Parallel()
	u := newPromptUI(t)
	u.Update(promptOpened("a"))
	u.Update(promptOpened("b"))
	u.Update(promptOpened("c"))

	u.Update(pubsub.Event[permission.PermissionRequest]{Type: pubsub.DeletedEvent, Payload: promptFor("b")})
	require.Equal(t, "a", shownPrompt(u))
	u.Update(pubsub.Event[permission.PermissionRequest]{Type: pubsub.DeletedEvent, Payload: promptFor("a")})

	require.Equal(t, "c", shownPrompt(u))
}
