package remote_test

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

// updateNews returns the update news among msgs.
func updateNews(msgs []tea.Msg) []tea.Msg {
	var out []tea.Msg
	for _, m := range msgs {
		switch m.(type) {
		case remote.HostUpdateReady, remote.HostUpdateFailed, app.UpdateAvailableMsg:
			out = append(out, m)
		}
	}
	return out
}

// awaitNews waits until the stream has sent want update news, and returns
// it.
func awaitNews(t *testing.T, w *remote.Workspace, msgs <-chan tea.Msg, want int) []tea.Msg {
	t.Helper()
	settle(t, w)
	var got []tea.Msg
	require.Eventually(t, func() bool {
		got = append(got, updateNews(drain(msgs))...)
		return len(got) >= want
	}, 5*time.Second, 10*time.Millisecond)
	settle(t, w)
	return append(got, updateNews(drain(msgs))...)
}

var readyWithAJob = &api.UpdateReady{BuildID: "new", Jobs: []api.Job{{ID: "J1", Command: "npm run dev"}}}

func TestAnUpdateReadyReachesTheTUI(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{UpdateReady: readyWithAJob})

	require.Equal(t, []tea.Msg{remote.HostUpdateReady{Ready: readyWithAJob}}, awaitNews(t, w, msgs, 1))
}

func TestTheSameUpdateReadyIsToldOnce(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{UpdateReady: readyWithAJob})
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Busy: true, UpdateReady: readyWithAJob})

	require.Len(t, awaitNews(t, w, msgs, 1), 1)
}

func TestAnUpdateReadyWithOtherJobsIsToldAgain(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)
	noJobs := &api.UpdateReady{BuildID: "new", Jobs: []api.Job{}}

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{UpdateReady: readyWithAJob})
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{UpdateReady: noJobs})

	require.Equal(t, []tea.Msg{remote.HostUpdateReady{Ready: readyWithAJob}, remote.HostUpdateReady{Ready: noJobs}}, awaitNews(t, w, msgs, 2))
}

func TestAWithdrawnUpdateReadyIsTold(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{UpdateReady: readyWithAJob})
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{})

	require.Equal(t, []tea.Msg{remote.HostUpdateReady{Ready: readyWithAJob}, remote.HostUpdateReady{}}, awaitNews(t, w, msgs, 2))
}

func TestAnInstanceWithNoUpdateTellsNothing(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Busy: true})
	settle(t, w)
	time.Sleep(50 * time.Millisecond)

	require.Empty(t, updateNews(drain(msgs)))
}

func TestAnUpdateReadyInTheFirstSnapshotReachesTheTUI(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("instance.get", api.InstanceState{UpdateReady: readyWithAJob})
	w := attach(t, f)
	msgs := stream(t, w)

	inst := api.InstanceState{UpdateReady: readyWithAJob}
	f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{api.ScopeGlobal: {Instance: &inst}}})

	require.Equal(t, []tea.Msg{remote.HostUpdateReady{Ready: readyWithAJob}}, awaitNews(t, w, msgs, 1))
}

func TestANewerReleaseReachesTheTUIOnce(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.info.Version = "1.0.0"
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{UpdateAvailable: &api.UpdateAvailable{Version: "1.1.0"}})
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Busy: true, UpdateAvailable: &api.UpdateAvailable{Version: "1.1.0"}})

	require.Equal(t, []tea.Msg{app.UpdateAvailableMsg{CurrentVersion: "1.0.0", LatestVersion: "1.1.0"}}, awaitNews(t, w, msgs, 1))
}

func TestANewerReleaseFromADevelopmentHostSaysSo(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.info.Version = "devel"
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{UpdateAvailable: &api.UpdateAvailable{Version: "1.1.0"}})

	require.Equal(t, []tea.Msg{app.UpdateAvailableMsg{CurrentVersion: "devel", LatestVersion: "1.1.0", IsDevelopment: true}}, awaitNews(t, w, msgs, 1))
}

func TestAFailedUpdateReachesTheTUIOnce(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)
	failed := &api.UpdateFailed{BuildID: "bad", Reason: "new binary failed its check"}

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{UpdateFailed: failed})
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Busy: true, UpdateFailed: failed})
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{})

	require.Equal(t, []tea.Msg{remote.HostUpdateFailed{Failed: failed}, remote.HostUpdateFailed{}}, awaitNews(t, w, msgs, 2))
}
