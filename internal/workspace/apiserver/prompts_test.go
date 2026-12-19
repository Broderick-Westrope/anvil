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

func TestAPromptRaisedWhileTheAudienceIsRecomputedStaysOpen(t *testing.T) {
	h := start(t, false)

	open := apiserver.PublishPromptDuringReaddress(h.s, api.PermissionRequest{ID: "late", SessionID: "s-late", ToolName: "bash"})

	require.True(t, open)
}

func TestPermissionGetReturnsTheWaitingPromptAsItLastChanged(t *testing.T) {
	h := start(t, false)
	gui := h.client("gui")
	events := stream(t, gui, []string{api.ScopeGlobal}, "")
	var got *api.PermissionRequest
	_, err := gui.Call(t.Context(), "permission.get", nil, &got)
	require.NoError(t, err)
	require.Nil(t, got, "nothing waits yet")

	promptIn(h, "s-prompt", "call-1")
	opened := nextPrompt(t, events)
	apiserver.RecordPermissionUpdate(h.s, permission.PermissionRequest{
		ID: opened.ID, SessionID: opened.SessionID, ToolCallID: opened.ToolCallID, ToolName: opened.ToolName,
		Input: opened.Input, BouncerNote: "reviewed: looks safe",
	})
	nextPrompt(t, events)

	_, err = gui.Call(t.Context(), "permission.get", nil, &got)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, opened.ID, got.ID)
	require.Equal(t, "reviewed: looks safe", got.BouncerNote)
}

func TestAPromptOpensOrderedAndIsReaddressedAsState(t *testing.T) {
	h := start(t, false)
	a, b := h.client("a"), h.client("b")
	view(t, a, "s-prompt", true)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	promptIn(h, "s-prompt", "call-1")
	opened := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionRequested })
	require.Equal(t, api.ClassOrdered, opened[len(opened)-1].Class)

	view(t, b, "s-prompt", true)
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionReviewed })
	readdressed := got[len(got)-1]
	require.Equal(t, api.ClassState, readdressed.Class)
	var p api.PermissionRequest
	require.NoError(t, json.Unmarshal(readdressed.Data, &p))
	require.Equal(t, api.Audience{ClientIDs: []string{"a", "b"}}, p.Audience, "a second viewer joins the audience")
}

func TestAPresenceChangeReaddressesOnlyThePromptsWhoseAudienceChanged(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	promptIn(h, "s-a", "call-a")
	nextPrompt(t, events)
	promptIn(h, "s-b", "call-b")
	second := nextPrompt(t, events)

	view(t, h.client("a"), "s-b", true)

	readdressed := nextPrompt(t, events)
	require.Equal(t, second.ID, readdressed.ID, "the prompt nobody started viewing keeps its audience")
	require.Equal(t, api.Audience{ClientIDs: []string{"a"}}, readdressed.Audience)
}

func TestAnsweringAPromptStopsOnlyItsCountdown(t *testing.T) {
	h := start(t, false)
	timers := usePromptTimers(h.s)
	gui := h.client("gui")
	events := stream(t, gui, []string{api.ScopeGlobal}, "")
	promptIn(h, "s-a", "call-a")
	first := nextPrompt(t, events)
	promptIn(h, "s-b", "call-b")
	nextPrompt(t, events)
	require.Len(t, timers.running(), 2)

	_, err := gui.Call(t.Context(), "permission.answer", map[string]any{"id": first.ID, "decision": "deny"}, nil)
	require.NoError(t, err)
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionResolved })

	running := timers.running()
	require.Len(t, running, 1, "the answered prompt stops counting down")
	running[0].f()
	require.Equal(t, "s-b", nextNotification(t, events).SessionID, "the prompt still waiting keeps counting down")
}

func TestAnUnviewedPromptNotifiesWithItsSessionsTitle(t *testing.T) {
	h := start(t, false)
	timers := usePromptTimers(h.s)
	sess, err := h.f.Sessions.Create(h.f.Context, "Fix the build", "/tmp")
	require.NoError(t, err)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	promptIn(h, sess.ID, "call-1")
	nextPrompt(t, events)

	timers.running()[0].f()

	require.Equal(t, "Fix the build", nextNotification(t, events).SessionTitle)
}

func TestAPromptNotifiesOnceAndNotAfterAViewerArrives(t *testing.T) {
	tests := map[string]func(t *testing.T, h *harness, events <-chan api.Event, timer *promptTimer){
		"fired twice": func(t *testing.T, _ *harness, events <-chan api.Event, timer *promptTimer) {
			timer.f()
			require.Equal(t, "s-prompt", nextNotification(t, events).SessionID)
			timer.f()
		},
		"fired after a viewer arrived": func(t *testing.T, h *harness, events <-chan api.Event, timer *promptTimer) {
			view(t, h.client("a"), "s-prompt", true)
			nextPrompt(t, events)
			timer.f()
		},
	}
	for name, fire := range tests {
		t.Run(name, func(t *testing.T) {
			h := start(t, false)
			timers := usePromptTimers(h.s)
			events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
			promptIn(h, "s-prompt", "call-1")
			nextPrompt(t, events)

			fire(t, h, events, timers.running()[0])
			apiserver.RecordNotification(h.s, notify.Notification{SessionID: "sentinel", Type: notify.TypeAgentFinished})

			require.Equal(t, "sentinel", nextNotification(t, events).SessionID, "the prompt mustn't notify again")
		})
	}
}
