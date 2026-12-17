package remote

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

func TestAResyncSnapshotReplacesTheLiveState(t *testing.T) {
	t.Parallel()
	l := newLiveState()
	l.calls["gone"] = api.SubagentCallChanged{CallID: "gone", SessionID: "child", State: "running"}
	l.jobs["001"] = api.Job{ID: "001"}
	l.background["bg"] = api.BackgroundTask{CallID: "bg"}

	l.applySnapshot(api.ScopeSessionPrefix+"*", api.ScopeSnapshot{SubagentCalls: []api.SubagentCallChanged{{CallID: "new", SessionID: "c2", State: "running"}}})
	l.applySnapshot(api.ScopeProject, api.ScopeSnapshot{})
	l.applySnapshot(api.ScopeGlobal, api.ScopeSnapshot{})

	_, stillRunning := l.runningCall("child")
	require.False(t, stillRunning, "a call that ended while the stream was away is dropped")
	_, ok := l.runningCall("c2")
	require.True(t, ok)
	require.Empty(t, l.jobs)
	require.Empty(t, l.background)
}

func TestANewerCallCopyWins(t *testing.T) {
	t.Parallel()
	l := newLiveState()
	l.setCall(api.SubagentCallChanged{CallID: "c", State: "completed", UpdatedAt: 20})
	l.setCall(api.SubagentCallChanged{CallID: "c", State: "running", UpdatedAt: 10})

	require.Equal(t, "completed", l.calls["c"].State)
}

func TestALaterCallCopyReplacesAnEarlierOne(t *testing.T) {
	t.Parallel()
	l := newLiveState()
	l.setCall(api.SubagentCallChanged{CallID: "c", State: "running", UpdatedAt: 10})
	l.setCall(api.SubagentCallChanged{CallID: "c", State: "completed", UpdatedAt: 20})

	require.Equal(t, "completed", l.calls["c"].State)
}

func TestACallCopyFromTheSameMomentReplacesTheStoredOne(t *testing.T) {
	t.Parallel()
	l := newLiveState()
	l.setCall(api.SubagentCallChanged{CallID: "c", State: "running", UpdatedAt: 10})
	l.setCall(api.SubagentCallChanged{CallID: "c", State: "completed", UpdatedAt: 10})

	require.Equal(t, "completed", l.calls["c"].State)
}
