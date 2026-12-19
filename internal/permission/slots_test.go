package permission

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

func promptRequest(sessionID, toolCallID string) CreatePermissionRequest {
	return CreatePermissionRequest{
		SessionID: sessionID, ToolCallID: toolCallID, ToolName: "bash", Action: "execute", Input: "echo " + toolCallID, Path: "/tmp",
	}
}

func TestPromptsInDifferentSessionTreesWaitAtOnce(t *testing.T) {
	t.Parallel()

	service := NewPermissionService("/tmp", config.YoloOff, nil, nil).(*permissionService)
	events := service.Subscribe(t.Context())

	var wg sync.WaitGroup
	wg.Go(func() { _, _ = service.Request(t.Context(), promptRequest("a", "tc-a")) })
	wg.Go(func() { _, _ = service.Request(t.Context(), promptRequest("b", "tc-b")) })

	first := recv(t, events).Payload
	second := recv(t, events).Payload
	require.ElementsMatch(t, []string{"a", "b"}, []string{first.SessionID, second.SessionID})

	service.Grant(first)
	service.Grant(second)
	wait(t, &wg)
	service.slotsMu.Lock()
	defer service.slotsMu.Unlock()
	require.Empty(t, service.slots, "each tree's slot is freed once its prompt ends")
}

func TestPromptsInOneSessionTreeWaitInTurn(t *testing.T) {
	t.Parallel()

	roots := map[string]string{"child": "root"}
	service := NewPermissionService("/tmp", config.YoloOff, nil, nil, WithSessionRoots(func(_ context.Context, id string) string {
		return roots[id]
	})).(*permissionService)
	events := service.Subscribe(t.Context())
	waiting := make(chan string, 2)
	service.beforePromptLock = func(o CreatePermissionRequest) { waiting <- o.SessionID }

	var wg sync.WaitGroup
	wg.Go(func() { _, _ = service.Request(t.Context(), promptRequest("root", "tc-root")) })
	require.Equal(t, "root", recv(t, waiting))
	first := recv(t, events).Payload

	wg.Go(func() { _, _ = service.Request(t.Context(), promptRequest("child", "tc-child")) })
	require.Equal(t, "child", recv(t, waiting))
	select {
	case ev := <-events:
		t.Fatalf("the child prompted while its root's prompt waited: %+v", ev.Payload)
	case <-time.After(50 * time.Millisecond):
	}

	service.Grant(first)
	second := recv(t, events).Payload
	require.Equal(t, "child", second.SessionID)
	require.Equal(t, "root", second.RootSessionID)
	service.Grant(second)
	wait(t, &wg)
	service.slotsMu.Lock()
	defer service.slotsMu.Unlock()
	require.Empty(t, service.slots, "a tree's slot is freed once its prompts end")
}

func TestAnsweringAPromptByIDLeavesOtherTreesPromptsWaiting(t *testing.T) {
	t.Parallel()

	service := NewPermissionService("/tmp", config.YoloOff, nil, nil).(*permissionService)
	events := service.Subscribe(t.Context())

	var wg sync.WaitGroup
	results := make(chan string, 2)
	request := func(sessionID string) {
		res, err := service.Request(t.Context(), promptRequest(sessionID, "tc-"+sessionID))
		if err == nil && res.Granted {
			results <- sessionID
		}
	}
	wg.Go(func() { request("a") })
	first := recv(t, events).Payload
	wg.Go(func() { request("b") })
	second := recv(t, events).Payload

	require.Equal(t, []PendingPermission{
		{ID: first.ID, SessionID: "a", ToolCallID: "tc-a", ToolName: "bash"},
		{ID: second.ID, SessionID: "b", ToolCallID: "tc-b", ToolName: "bash"},
	}, service.PendingRequests(), "pending prompts are listed oldest first")

	require.True(t, service.Answer(second.ID, "", true, ""))
	require.Equal(t, "b", recv(t, results))
	oldest, ok := service.PendingRequest()
	require.True(t, ok)
	require.Equal(t, first.ID, oldest.ID)
	require.Len(t, service.PendingRequests(), 1)

	require.True(t, service.Answer(first.ID, "", true, ""))
	require.Equal(t, "a", recv(t, results))
	require.Empty(t, service.PendingRequests())
	wait(t, &wg)
}
