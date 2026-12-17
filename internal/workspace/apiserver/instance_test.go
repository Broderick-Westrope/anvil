package apiserver_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

func TestInfoListsTheChiefSessions(t *testing.T) {
	h := start(t, false)
	chiefID, _ := chiefWithLead(t, h)

	info, err := h.client("gui").Info(t.Context())
	require.NoError(t, err)

	require.Equal(t, []string{chiefID}, info.Instance.ChiefSessionIDs)
}

func TestInstanceEntityFollowsBusy(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })
	var snap api.Snapshot
	require.NoError(t, jsonUnmarshal(got[len(got)-1].Data, &snap))
	inst := snap.Scopes[api.ScopeGlobal].Instance
	require.NotNil(t, inst)
	require.True(t, inst.Ready)
	require.False(t, inst.Busy)
	require.Equal(t, "test-build", inst.BuildID)

	release := make(chan struct{})
	h.f.Provider.Enqueue(branchfixtureHeld("held", release))
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hi"}, nil)
	require.NoError(t, err)

	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventInstanceChanged && instanceOf(t, ev).Busy })
	close(release)
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventInstanceChanged && !instanceOf(t, ev).Busy })
}

func instanceOf(t *testing.T, ev api.Event) api.InstanceState {
	t.Helper()
	var inst api.InstanceState
	require.NoError(t, jsonUnmarshal(ev.Data, &inst))
	return inst
}
