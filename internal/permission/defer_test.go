package permission

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/config"
)

func TestDeferringPromptsWithdrawsAWaitingPrompt(t *testing.T) {
	t.Parallel()
	service := NewPermissionService("/tmp", config.YoloOff, nil, nil)
	prompts := service.Subscribe(t.Context())
	notes := service.SubscribeNotifications(t.Context())

	errs := make(chan error, 1)
	go func() {
		_, err := service.Request(t.Context(), promptRequest("s", "tc-1"))
		errs <- err
	}()
	prompt := recv(t, prompts).Payload
	require.False(t, recv(t, notes).Payload.Deferred, "the request's own notification")

	service.(Deferrer).DeferPrompts()

	require.ErrorIs(t, recv(t, errs), ErrDeferred)
	note := recv(t, notes).Payload
	require.Equal(t, PermissionNotification{ToolCallID: "tc-1", RequestID: prompt.ID, Deferred: true}, note)
	require.Empty(t, service.(PendingLister).PendingRequests())
}

func TestARequestWhilePromptsAreDeferredIsDeferredAtOnce(t *testing.T) {
	t.Parallel()
	service := NewPermissionService("/tmp", config.YoloOff, nil, nil)
	service.(Deferrer).DeferPrompts()

	_, err := service.Request(t.Context(), promptRequest("s", "tc-1"))

	require.ErrorIs(t, err, ErrDeferred)
}

func TestResumingPromptsAsksAgain(t *testing.T) {
	t.Parallel()
	service := NewPermissionService("/tmp", config.YoloOff, nil, nil)
	prompts := service.Subscribe(t.Context())
	service.(Deferrer).DeferPrompts()
	service.(Deferrer).ResumePrompts()

	results := make(chan RequestResult, 1)
	go func() {
		res, _ := service.Request(t.Context(), promptRequest("s", "tc-1"))
		results <- res
	}()
	service.Grant(recv(t, prompts).Payload)

	require.True(t, recv(t, results).Granted)
}

func TestARuleStillDecidesWhilePromptsAreDeferred(t *testing.T) {
	t.Parallel()
	rules := []config.PermissionRule{{ToolPattern: "bash", Action: config.PermissionAllow}}
	service := NewPermissionService("/tmp", config.YoloOff, rules, nil)
	service.(Deferrer).DeferPrompts()

	res, err := service.Request(t.Context(), promptRequest("s", "tc-1"))

	require.NoError(t, err)
	require.True(t, res.Granted)
}
