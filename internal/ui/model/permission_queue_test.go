package model

import (
	"image"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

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

type promptUIWorkspace struct{ permissionsUIWorkspace }

func (promptUIWorkspace) PermissionGrant(permission.PermissionRequest)        {}
func (promptUIWorkspace) PermissionDeny(permission.PermissionRequest, string) {}

func newPromptUI(t *testing.T) *UI {
	t.Helper()
	u, ws := newSubagentUI(t)
	u.com.Workspace = promptUIWorkspace{permissionsUIWorkspace{ws}}
	return u
}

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

func TestAPromptSentAgainWhileQueuedIsShownOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		u := newPromptUI(t)
		u.Update(promptOpened("a"))
		u.Update(promptOpened("b"))
		u.Update(promptOpened("b"))
		u.Update(promptAnswered("a"))
		require.Equal(t, "b", shownPrompt(u))
		time.Sleep(2 * time.Second)

		u.handleDialogMsg(tea.KeyPressMsg{Code: 'a', Text: "a"})

		require.Empty(t, shownPrompt(u))
	})
}

func TestAReviewForAQueuedPromptShowsWhenItOpens(t *testing.T) {
	t.Parallel()
	u := newPromptUI(t)
	u.Update(promptOpened("a"))
	u.Update(promptOpened("b"))
	reviewed := promptFor("b")
	reviewed.Review = &permission.ReviewSummary{Effect: "allow", Reason: "routine read"}

	u.Update(pubsub.Event[permission.PermissionRequest]{Type: pubsub.UpdatedEvent, Payload: reviewed})
	u.Update(promptAnswered("a"))

	require.Equal(t, "b", shownPrompt(u))
	scr := uv.NewScreenBuffer(120, 40)
	u.dialog.Dialog(dialog.PermissionsID).Draw(scr, image.Rect(0, 0, 120, 40))
	require.Contains(t, ansi.Strip(scr.Render()), "routine read")
}
