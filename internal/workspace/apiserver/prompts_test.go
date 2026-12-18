package apiserver_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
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

func TestAClientAnswersAnyWaitingPromptByID(t *testing.T) {
	h := start(t, false)
	gui := h.client("gui")
	events := stream(t, gui, []string{api.ScopeGlobal}, "")
	promptIn(h, "s-a", "call-a")
	nextPrompt(t, events)
	second := promptIn(h, "s-b", "call-b")
	newer := nextPrompt(t, events)

	_, err := gui.Call(t.Context(), "permission.answer", map[string]any{"id": newer.ID, "decision": "allow_once"}, nil)
	require.NoError(t, err)
	require.True(t, (<-second).Granted)
}

func TestTheSnapshotListsEveryWaitingPromptWithItsAudience(t *testing.T) {
	h := start(t, false)
	a := h.client("a")
	view(t, a, "s-b", true)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	promptIn(h, "s-a", "call-a")
	older := nextPrompt(t, events)
	promptIn(h, "s-b", "call-b")
	newer := nextPrompt(t, events)

	snap := until(t, stream(t, h.client("late"), []string{api.ScopeGlobal}, ""), func(ev api.Event) bool { return ev.Type == api.EventSnapshot })
	var got api.Snapshot
	require.NoError(t, json.Unmarshal(snap[len(snap)-1].Data, &got))
	global := got.Scopes[api.ScopeGlobal]
	require.Equal(t, []api.PermissionRequest{older, newer}, global.PendingPermissions)
	require.Equal(t, api.Audience{ClientIDs: []string{"a"}}, global.PendingPermissions[1].Audience)
	require.Equal(t, older.ID, global.PendingPermission.ID)
	require.Equal(t, api.Audience{All: true}, global.PendingPermission.Audience)
}

func TestAHostsEndpointListsTheSessionOfEveryWaitingPrompt(t *testing.T) {
	f := branchfixture.New(t)
	_, sessionIDs := listenHost(t, f)
	h := &harness{f: f}

	promptIn(h, "s-a", "call-a")
	promptIn(h, "s-b", "call-b")

	requireSessionIDs(t, sessionIDs, []string{"s-a", "s-b"}, "both sessions wait on a person")
}

// promptTimers stands in for the server's prompt timers, firing each only
// when the test says.
type promptTimers struct {
	mu     sync.Mutex
	timers []*promptTimer
}

type promptTimer struct {
	d       time.Duration
	f       func()
	stopped bool
}

func usePromptTimers(s *apiserver.Server) *promptTimers {
	pt := &promptTimers{}
	apiserver.SetPromptTimer(s, func(d time.Duration, f func()) func() bool {
		pt.mu.Lock()
		defer pt.mu.Unlock()
		timer := &promptTimer{d: d, f: f}
		pt.timers = append(pt.timers, timer)
		return func() bool {
			pt.mu.Lock()
			defer pt.mu.Unlock()
			was := !timer.stopped
			timer.stopped = true
			return was
		}
	})
	return pt
}

// running returns the timers not stopped.
func (pt *promptTimers) running() []*promptTimer {
	pt.mu.Lock()
	defer pt.mu.Unlock()
	var out []*promptTimer
	for _, timer := range pt.timers {
		if !timer.stopped {
			out = append(out, timer)
		}
	}
	return out
}

func nextNotification(t *testing.T, events <-chan api.Event) api.Notification {
	t.Helper()
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventNotification })
	var n api.Notification
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &n))
	return n
}

func TestAPromptNobodyViewsFor30SecondsNotifiesEveryClient(t *testing.T) {
	h := start(t, false)
	timers := usePromptTimers(h.s)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	promptIn(h, "s-prompt", "call-1")
	nextPrompt(t, events)

	running := timers.running()
	require.Len(t, running, 1)
	require.Equal(t, 30*time.Second, running[0].d)
	running[0].f()

	n := nextNotification(t, events)
	require.Equal(t, "permission_waiting", n.Type)
	require.Equal(t, "s-prompt", n.SessionID)
	require.Equal(t, api.Audience{All: true}, n.Audience)
}

func TestAViewedPromptWaitsToNotifyUntilItsViewerLeaves(t *testing.T) {
	h := start(t, false)
	timers := usePromptTimers(h.s)
	a := h.client("a")
	view(t, a, "s-prompt", true)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	promptIn(h, "s-prompt", "call-1")
	nextPrompt(t, events)
	require.Empty(t, timers.running(), "a viewed prompt doesn't count down")

	view(t, a, "s-prompt", false)
	nextPrompt(t, events)
	require.Len(t, timers.running(), 1, "an unviewed prompt counts down")

	view(t, a, "s-prompt", true)
	nextPrompt(t, events)
	require.Empty(t, timers.running(), "a viewer coming back stops the countdown")
}

func TestANotificationIsAddressedToItsSessionTreesViewers(t *testing.T) {
	h := start(t, false)
	root, err := h.f.Sessions.Create(h.f.Context, "root", "/tmp")
	require.NoError(t, err)
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, "call-task", root.ID, "child")
	require.NoError(t, err)
	view(t, h.client("a"), root.ID, true)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")

	apiserver.RecordNotification(h.s, notify.Notification{SessionID: child.ID, Type: notify.TypeAgentFinished})
	require.Equal(t, api.Audience{ClientIDs: []string{"a"}}, nextNotification(t, events).Audience)

	apiserver.RecordNotification(h.s, notify.Notification{SessionID: "unviewed", Type: notify.TypeAgentFinished})
	require.Equal(t, api.Audience{All: true}, nextNotification(t, events).Audience)
}
