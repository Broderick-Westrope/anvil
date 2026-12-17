package permission

import (
	"sync"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/stretchr/testify/require"
)

func TestAnswer_FirstAnswerWinsAndResolvesBeforePublishing(t *testing.T) {
	t.Parallel()

	service := NewPermissionService("/tmp", config.YoloOff, nil, nil)
	svc := service.(*permissionService)
	events := service.Subscribe(t.Context())

	var notified []PermissionNotification
	var pendingWhenNotified []bool
	svc.TapNotifications(func(ev pubsub.Event[PermissionNotification]) {
		notified = append(notified, ev.Payload)
		_, pending := service.PendingRequest()
		pendingWhenNotified = append(pendingWhenNotified, pending)
	})

	var wg sync.WaitGroup
	var result RequestResult
	wg.Go(func() {
		var err error
		result, err = service.Request(t.Context(), CreatePermissionRequest{
			SessionID: "s1", ToolName: "bash", Action: "execute", Input: "echo hi", Path: "/tmp",
		})
		require.NoError(t, err)
	})
	req := recv(t, events).Payload

	require.False(t, svc.Answer("not-the-prompt", "", true, ""), "an unknown prompt can't be answered")
	require.True(t, svc.Answer(req.ID, "", false, "no"))
	require.False(t, svc.Answer(req.ID, "", true, ""), "a second answer must lose")
	wait(t, &wg)

	require.False(t, result.Granted)
	resolved := 0
	for i, n := range notified {
		if n.Granted || n.Denied {
			resolved++
			require.True(t, n.Denied)
			require.False(t, pendingWhenNotified[i], "the prompt must stop being pending before its resolution is published")
		}
	}
	require.Equal(t, 1, resolved)
}
