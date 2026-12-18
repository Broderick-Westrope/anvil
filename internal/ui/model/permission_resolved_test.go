package model

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/stretchr/testify/require"
)

func TestThePermissionDialogClosesWhenAnotherClientAnswers(t *testing.T) {
	t.Parallel()
	u, _ := newTimerTestUI()
	u.dialog.OpenDialog(dialog.NewPermissions(u.com, permission.PermissionRequest{ID: "p1", ToolCallID: "tc1", ToolName: "bash"}))

	u.handlePermissionNotification(permission.PermissionNotification{ToolCallID: "tc1"})
	require.True(t, u.dialog.ContainsDialog(dialog.PermissionsID), "announcing the prompt leaves it open")

	u.handlePermissionNotification(permission.PermissionNotification{ToolCallID: "other", RequestID: "p0", Granted: true})
	require.True(t, u.dialog.ContainsDialog(dialog.PermissionsID), "another prompt's answer leaves it open")

	u.handlePermissionNotification(permission.PermissionNotification{ToolCallID: "tc1", RequestID: "p1", Denied: true})
	require.False(t, u.dialog.ContainsDialog(dialog.PermissionsID))
}

func TestANotificationWithoutARequestIDLeavesAPromptWithoutOneOpen(t *testing.T) {
	t.Parallel()
	u, _ := newTimerTestUI()
	u.dialog.OpenDialog(dialog.NewPermissions(u.com, permission.PermissionRequest{ToolCallID: "tc1", ToolName: "bash"}))

	u.handlePermissionNotification(permission.PermissionNotification{ToolCallID: "tc1", Granted: true})

	require.True(t, u.dialog.ContainsDialog(dialog.PermissionsID), "only an answer naming the prompt closes it")
}

func TestAPromptARestartWithdrewShowsItsCallWaitingForTheRestart(t *testing.T) {
	t.Parallel()
	u, _ := newTimerTestUI()
	item := toolItemIn(u, "a1", runningBash("tc1", 0))
	u.chat.SetMessages(item)
	u.dialog.OpenDialog(dialog.NewPermissions(u.com, permission.PermissionRequest{ID: "p1", ToolCallID: "tc1", ToolName: "bash"}))

	u.handlePermissionNotification(permission.PermissionNotification{ToolCallID: "tc1", RequestID: "p1", Deferred: true})

	require.Equal(t, chat.ToolStatusWaitingForRestart, item.Status())
	require.False(t, u.dialog.ContainsDialog(dialog.PermissionsID))
}
