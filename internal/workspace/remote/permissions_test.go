package remote_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

func prompt(id string) api.PermissionRequest {
	return api.PermissionRequest{ID: id, SessionID: "s-" + id, ToolCallID: "tc-" + id, ToolName: "bash"}
}

func pendingPrompt(id string) permission.PendingPermission {
	return permission.PendingPermission{ID: id, SessionID: "s-" + id, ToolCallID: "tc-" + id, ToolName: "bash"}
}

func pendingID(w *remote.Workspace) string {
	p, ok := w.PermissionPending()
	if !ok {
		return ""
	}
	return p.ID
}

func TestASecondPromptWaitsBehindTheFirst(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	f.publish(t, api.ScopeGlobal, api.EventPermissionRequested, prompt("a"))
	f.publish(t, api.ScopeGlobal, api.EventPermissionRequested, prompt("b"))
	reviewed := prompt("a")
	reviewed.ToolName = "edit"
	f.publish(t, api.ScopeGlobal, api.EventPermissionReviewed, reviewed)
	settle(t, w)
	got, ok := w.PermissionPending()
	require.True(t, ok)
	want := pendingPrompt("a")
	want.ToolName = "edit"
	require.Equal(t, want, got, "the reviewed copy replaces the first in place")

	f.publish(t, api.ScopeGlobal, api.EventPermissionResolved, api.PermissionResolved{ToolCallID: "tc-a", Outcome: api.PermissionGranted})
	settle(t, w)
	require.Equal(t, "b", pendingID(w))

	f.publish(t, api.ScopeGlobal, api.EventPermissionResolved, api.PermissionResolved{ToolCallID: "tc-b", Outcome: api.PermissionDenied})
	settle(t, w)
	_, ok = w.PermissionPending()
	require.False(t, ok)
}

func TestAResolvedPromptIsFoundByItsRequestID(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	f.publish(t, api.ScopeGlobal, api.EventPermissionRequested, prompt("a"))
	f.publish(t, api.ScopeGlobal, api.EventPermissionRequested, prompt("b"))

	f.publish(t, api.ScopeGlobal, api.EventPermissionResolved, api.PermissionResolved{RequestID: "a", Outcome: api.PermissionGranted})
	settle(t, w)

	require.Equal(t, "b", pendingID(w))
}

func TestAGlobalSnapshotReplacesThePendingPrompts(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		global api.ScopeSnapshot
		want   string
	}{
		"several":    {global: api.ScopeSnapshot{PendingPermissions: []api.PermissionRequest{prompt("c"), prompt("d")}}, want: "c"},
		"one":        {global: api.ScopeSnapshot{PendingPermission: ptr(prompt("c"))}, want: "c"},
		"both forms": {global: api.ScopeSnapshot{PendingPermission: ptr(prompt("c")), PendingPermissions: []api.PermissionRequest{prompt("c"), prompt("d")}}, want: "c"},
		"none":       {global: api.ScopeSnapshot{}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			stream(t, w)
			f.publish(t, api.ScopeGlobal, api.EventPermissionRequested, prompt("a"))

			f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{api.ScopeGlobal: tc.global}})
			settle(t, w)
			require.Equal(t, tc.want, pendingID(w))

			f.publish(t, api.ScopeGlobal, api.EventPermissionResolved, api.PermissionResolved{RequestID: tc.want, Outcome: api.PermissionGranted})
			settle(t, w)
			next := ""
			if len(tc.global.PendingPermissions) > 1 {
				next = tc.global.PendingPermissions[1].ID
			}
			require.Equal(t, next, pendingID(w))
		})
	}
}

func ptr[T any](v T) *T { return &v }
