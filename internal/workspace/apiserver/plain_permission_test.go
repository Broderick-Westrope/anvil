package apiserver_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

// pendingPrompt opens a bash prompt in s-prompt and returns its wire form
// and its result.
func pendingPrompt(t *testing.T, h *harness, events <-chan api.Event) (api.PermissionRequest, <-chan permission.RequestResult) {
	t.Helper()
	result := prompt(t, h)
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionRequested })
	var pending api.PermissionRequest
	require.NoError(t, jsonUnmarshal(got[len(got)-1].Data, &pending))
	return pending, result
}

// requestNow asks for input in s-prompt and returns the result if it
// arrives without a person answering.
func requestNow(t *testing.T, h *harness, input string) (permission.RequestResult, bool) {
	t.Helper()
	out := make(chan permission.RequestResult, 1)
	go func() {
		res, err := h.f.Permissions.Request(h.f.Context, permission.CreatePermissionRequest{
			SessionID: "s-prompt", ToolCallID: "call-again", ToolName: "bash", Action: "execute", Input: input, Path: "/tmp",
		})
		if err == nil {
			out <- res
		}
	}()
	select {
	case res := <-out:
		return res, true
	case <-time.After(time.Second):
		return permission.RequestResult{}, false
	}
}

func TestAllowSessionTakesEachSplitPattern(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	pending, result := pendingPrompt(t, h, events)

	var got api.PermissionAnswerResult
	_, err := c.Call(t.Context(), "permission.answer", map[string]any{
		"id": pending.ID, "decision": "allow_session", "tool_pattern": "bash", "input_patterns": []string{"rm -rf build", "ls *"},
	}, &got)
	require.NoError(t, err)

	require.Empty(t, got.RuleError)
	require.True(t, (<-result).Granted)
	res, ok := requestNow(t, h, "ls src")
	require.True(t, ok, "the second pattern's rule must be saved")
	require.True(t, res.Granted)
	_, ok = requestNow(t, h, "cat secrets")
	require.False(t, ok, "only the listed patterns are allowed")
}

func TestARuleThatFailsToSaveStillAllowsOnce(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	pending, result := pendingPrompt(t, h, events)

	var got api.PermissionAnswerResult
	_, err := c.Call(t.Context(), "permission.answer", map[string]any{
		"id": pending.ID, "decision": "allow_session", "tool_pattern": "bash", "input_patterns": []string{"ls *", "rm {"},
	}, &got)
	require.NoError(t, err)

	require.Contains(t, got.RuleError, "rm {")
	require.True(t, (<-result).Granted)
}
