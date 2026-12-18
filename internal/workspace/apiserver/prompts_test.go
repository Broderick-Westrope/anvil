package apiserver_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
)

// promptIn opens a permission prompt in sessionID and returns its result
// once answered.
func promptIn(h *harness, sessionID, toolCallID string) <-chan permission.RequestResult {
	out := make(chan permission.RequestResult, 1)
	go func() {
		res, err := h.f.Permissions.Request(h.f.Context, permission.CreatePermissionRequest{
			SessionID: sessionID, ToolCallID: toolCallID, ToolName: "bash", Action: "execute", Input: "echo " + toolCallID, Path: "/tmp",
		})
		if err == nil {
			out <- res
		}
	}()
	return out
}

// nextPrompt reads events until the next permission.requested or
// permission.reviewed and returns its prompt.
func nextPrompt(t *testing.T, events <-chan api.Event) api.PermissionRequest {
	t.Helper()
	got := until(t, events, func(ev api.Event) bool {
		return ev.Type == api.EventPermissionRequested || ev.Type == api.EventPermissionReviewed
	})
	var p api.PermissionRequest
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &p))
	return p
}

func TestAPromptNamesItsRootSession(t *testing.T) {
	h := start(t, false)
	root, err := h.f.Sessions.Create(h.f.Context, "root", "/tmp")
	require.NoError(t, err)
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, "call-task", root.ID, "child")
	require.NoError(t, err)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")

	promptIn(h, child.ID, "call-child")

	p := nextPrompt(t, events)
	require.Equal(t, child.ID, p.SessionID)
	require.Equal(t, root.ID, p.RootSessionID)
}

func view(t *testing.T, c *apiclient.Client, sessionID string, open bool) {
	t.Helper()
	_, err := c.Call(t.Context(), "client.presence", map[string]any{"session_id": sessionID, "open": open}, nil)
	require.NoError(t, err)
}

func TestAPromptNobodyViewsIsAddressedToEveryClient(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")

	promptIn(h, "s-prompt", "call-1")

	require.Equal(t, api.Audience{All: true}, nextPrompt(t, events).Audience)
}

func TestAPromptIsAddressedToTheClientsViewingItsSessionTree(t *testing.T) {
	h := start(t, false)
	root, err := h.f.Sessions.Create(h.f.Context, "root", "/tmp")
	require.NoError(t, err)
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, "call-task", root.ID, "child")
	require.NoError(t, err)
	other, err := h.f.Sessions.Create(h.f.Context, "other", "/tmp")
	require.NoError(t, err)
	a, b := h.client("a"), h.client("b")
	view(t, a, child.ID, true)
	view(t, b, other.ID, true)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")

	promptIn(h, root.ID, "call-root")

	require.Equal(t, api.Audience{ClientIDs: []string{"a"}}, nextPrompt(t, events).Audience)
}

func TestAPresenceChangeReaddressesOpenPrompts(t *testing.T) {
	h := start(t, false)
	root, err := h.f.Sessions.Create(h.f.Context, "root", "/tmp")
	require.NoError(t, err)
	a := h.client("a")
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	promptIn(h, root.ID, "call-root")
	opened := nextPrompt(t, events)
	require.Equal(t, api.Audience{All: true}, opened.Audience)

	view(t, a, root.ID, true)
	readdressed := nextPrompt(t, events)
	require.Equal(t, opened.ID, readdressed.ID)
	require.Equal(t, "echo call-root", readdressed.Input, "a readdressed prompt carries the whole prompt")
	require.Equal(t, api.Audience{ClientIDs: []string{"a"}}, readdressed.Audience)

	view(t, a, root.ID, false)
	require.Equal(t, api.Audience{All: true}, nextPrompt(t, events).Audience)
}
