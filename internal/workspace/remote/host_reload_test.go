package remote_test

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

func TestHostReloadAsksTheHostToRestartOnceConfirmed(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("instance.reload", map[string]any{})
	w := attach(t, f)

	require.True(t, w.ReloadsHost())
	require.NoError(t, w.HostReload(t.Context()))

	require.Equal(t, []map[string]any{{"confirmed": true}}, f.callsTo("instance.reload"))
}

func TestHostReloadPassesOnTheHostsRefusal(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.mu.Lock()
	f.errs["instance.reload"] = &api.Error{Reason: api.ReasonPreflightFailed, Message: "new binary failed its check: exit status 1"}
	f.mu.Unlock()

	err := attach(t, f).HostReload(t.Context())

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonPreflightFailed, wire.Reason)
}

// resyncOnto publishes a resync and snapshot onto epoch running buildID.
func resyncOnto(t *testing.T, f *fakeServer, epoch, buildID string) {
	t.Helper()
	f.publish(t, "", api.EventResync, nil)
	f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{
		api.ScopeGlobal: {Info: &api.Info{Protocol: api.Protocol, Epoch: epoch, BuildID: buildID}},
	}})
}

func hostRebuilds(msgs []tea.Msg) []remote.HostRebuilt {
	var got []remote.HostRebuilt
	for _, m := range msgs {
		if r, ok := m.(remote.HostRebuilt); ok {
			got = append(got, r)
		}
	}
	return got
}

func TestAHostRestartedOntoANewBuildTellsTheWindow(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.info.Epoch, f.info.BuildID = "e1", "b1"
	w := attach(t, f)
	msgs := stream(t, w)

	resyncOnto(t, f, "e2", "b2")
	settle(t, w)

	require.Equal(t, []remote.HostRebuilt{{BuildID: "b2"}}, hostRebuilds(drain(msgs)))
}

func TestAHostRestartedOntoTheSameBuildSaysNothing(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.info.Epoch, f.info.BuildID = "e1", "b1"
	w := attach(t, f)
	msgs := stream(t, w)

	resyncOnto(t, f, "e2", "b1")
	settle(t, w)

	require.Empty(t, hostRebuilds(drain(msgs)))
}
