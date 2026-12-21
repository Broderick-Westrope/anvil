package apiserver_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

func pendingPrompt(t *testing.T, h *harness, events <-chan api.Event) (api.PermissionRequest, <-chan permission.RequestResult) {
	t.Helper()
	result := prompt(t, h)
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionRequested })
	var pending api.PermissionRequest
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &pending))
	return pending, result
}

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

func TestSeveralRulesThatFailToSaveReportTheFirst(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	pending, result := pendingPrompt(t, h, events)

	var got api.PermissionAnswerResult
	_, err := c.Call(t.Context(), "permission.answer", map[string]any{
		"id": pending.ID, "decision": "allow_session", "tool_pattern": "bash", "input_patterns": []string{"rm {", "ls *", "cp {"},
	}, &got)
	require.NoError(t, err)

	require.Contains(t, got.RuleError, "rm {")
	require.NotContains(t, got.RuleError, "cp {")
	require.True(t, (<-result).Granted)
}

func TestAttachedAllowForSessionSendsTheDialogsPatterns(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	events := stream(t, h.client("watch"), []string{api.ScopeGlobal}, "")
	_, result := pendingPrompt(t, h, events)
	var perm permission.PermissionRequest
	require.Eventually(t, func() bool {
		p, ok := w.PermissionPending()
		perm = permission.PermissionRequest{ID: p.ID, SessionID: p.SessionID, ToolCallID: p.ToolCallID, ToolName: p.ToolName}
		return ok
	}, 5*time.Second, 20*time.Millisecond)

	for _, pattern := range []string{"rm -rf build", "ls *"} {
		require.NoError(t, w.PermissionGrantSession(perm.SessionID, perm.ToolName, pattern, config.PermissionAllow))
	}
	w.PermissionGrant(perm)

	require.True(t, (<-result).Granted)
	res, ok := requestNow(t, h, "ls src")
	require.True(t, ok)
	require.True(t, res.Granted)
	_, ok = requestNow(t, h, "cat secrets")
	require.False(t, ok)
}

func TestAConfirmPromptTakesOnlyAllowOnceOrDeny(t *testing.T) {
	h := start(t, false)
	h.f.Permissions.SetConfigRules([]config.PermissionRule{{ToolPattern: "bash", Action: config.PermissionConfirm}})
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	pending, result := pendingPrompt(t, h, events)
	require.NotEmpty(t, pending.ConfirmRule)

	for _, decision := range []string{"allow_session", "allow_forever"} {
		_, err := c.Call(t.Context(), "permission.answer", map[string]any{
			"id": pending.ID, "decision": decision, "tool_pattern": "bash", "input_patterns": []string{"rm *"},
		}, nil)
		require.ErrorContains(t, err, "confirm prompt takes only allow_once or deny")
	}

	_, err := c.Call(t.Context(), "permission.answer", map[string]any{"id": pending.ID, "decision": "allow_once"}, nil)
	require.NoError(t, err)
	require.True(t, (<-result).Granted)
}
