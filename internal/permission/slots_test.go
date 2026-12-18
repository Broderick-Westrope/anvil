package permission

import (
	"sync"
	"testing"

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

	service := NewPermissionService("/tmp", config.YoloOff, nil, nil)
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
}
