package remote_test

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
)

func addressed(id string, audience api.Audience) api.PermissionRequest {
	p := prompt(id)
	p.Audience = audience
	return p
}

func promptEvents(msgs []tea.Msg) []string {
	var out []string
	for _, m := range msgs {
		if ev, ok := m.(pubsub.Event[permission.PermissionRequest]); ok {
			out = append(out, string(ev.Type)+" "+ev.Payload.ID)
		}
	}
	return out
}

func TestOnlyPromptsAddressedToThisClientReachIt(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		audience api.Audience
		shown    bool
	}{
		"this client":    {audience: api.Audience{ClientIDs: []string{"gui", "tui"}}, shown: true},
		"every client":   {audience: api.Audience{All: true}, shown: true},
		"no audience":    {shown: true},
		"another client": {audience: api.Audience{ClientIDs: []string{"gui"}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			msgs := stream(t, w)

			f.publish(t, api.ScopeGlobal, api.EventPermissionRequested, addressed("a", tc.audience))
			settle(t, w)

			if !tc.shown {
				require.Empty(t, promptEvents(drain(msgs)))
				require.Empty(t, pendingID(w))
				return
			}
			require.Equal(t, []string{string(pubsub.CreatedEvent) + " a"}, promptEvents(drain(msgs)))
			require.Equal(t, "a", pendingID(w))
		})
	}
}

func TestAReaddressedPromptOpensAndClosesForThisClient(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)
	other := api.Audience{ClientIDs: []string{"gui"}}
	me := api.Audience{ClientIDs: []string{"tui"}}

	f.publish(t, api.ScopeGlobal, api.EventPermissionRequested, addressed("a", other))
	f.publish(t, api.ScopeGlobal, api.EventPermissionReviewed, addressed("a", me))
	f.publish(t, api.ScopeGlobal, api.EventPermissionReviewed, addressed("a", me))
	settle(t, w)
	require.Equal(t, []string{string(pubsub.CreatedEvent) + " a", string(pubsub.UpdatedEvent) + " a"}, promptEvents(drain(msgs)))
	require.Equal(t, "a", pendingID(w))

	f.publish(t, api.ScopeGlobal, api.EventPermissionReviewed, addressed("a", other))
	settle(t, w)
	require.Equal(t, []string{string(pubsub.DeletedEvent) + " a"}, promptEvents(drain(msgs)))
	require.Empty(t, pendingID(w))
}

func TestASnapshotKeepsOnlyThePromptsAddressedToThisClient(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	theirs := addressed("c", api.Audience{ClientIDs: []string{"gui"}})

	f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{api.ScopeGlobal: {
		PendingPermission:  &theirs,
		PendingPermissions: []api.PermissionRequest{theirs, addressed("d", api.Audience{All: true})},
	}}})
	settle(t, w)

	require.Equal(t, "d", pendingID(w))
}

func TestASnapshotOpensItsPromptsAndClosesThoseItNoLongerHolds(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)
	theirs := addressed("c", api.Audience{ClientIDs: []string{"gui"}})
	snapshot := func(prompts ...api.PermissionRequest) api.Snapshot {
		return api.Snapshot{Scopes: map[string]api.ScopeSnapshot{api.ScopeGlobal: {PendingPermissions: prompts}}}
	}

	f.publish(t, "", api.EventSnapshot, snapshot(prompt("a"), theirs))
	settle(t, w)
	require.Equal(t, []string{string(pubsub.CreatedEvent) + " a"}, promptEvents(drain(msgs)))

	f.publish(t, "", api.EventSnapshot, snapshot(prompt("a"), prompt("b")))
	settle(t, w)
	require.Equal(t, []string{string(pubsub.CreatedEvent) + " b"}, promptEvents(drain(msgs)), "a prompt already open stays as it is")

	f.publish(t, "", api.EventSnapshot, snapshot(prompt("b")))
	settle(t, w)
	require.Equal(t, []string{string(pubsub.DeletedEvent) + " a"}, promptEvents(drain(msgs)))
}

func TestAPromptKeepsItsRootSession(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)
	p := prompt("a")
	p.RootSessionID = "root"

	f.publish(t, api.ScopeGlobal, api.EventPermissionRequested, p)
	settle(t, w)

	for _, m := range drain(msgs) {
		if ev, ok := m.(pubsub.Event[permission.PermissionRequest]); ok {
			require.Equal(t, "root", ev.Payload.RootSessionID)
			return
		}
	}
	t.Fatal("the prompt never arrived")
}

func TestOnlyNotificationsAddressedToThisClientReachIt(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		audience api.Audience
		shown    bool
	}{
		"this client":    {audience: api.Audience{ClientIDs: []string{"tui"}}, shown: true},
		"every client":   {audience: api.Audience{All: true}, shown: true},
		"no audience":    {shown: true},
		"another client": {audience: api.Audience{ClientIDs: []string{"gui"}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			msgs := stream(t, w)

			f.publish(t, api.ScopeGlobal, api.EventNotification, api.Notification{SessionID: "s", Type: string(notify.TypeAgentFinished), Audience: tc.audience})
			settle(t, w)

			var got int
			for _, m := range drain(msgs) {
				if _, ok := m.(pubsub.Event[notify.Notification]); ok {
					got++
				}
			}
			require.Equal(t, tc.shown, got == 1)
		})
	}
}
