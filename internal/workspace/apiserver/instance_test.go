package apiserver_test

import (
	"encoding/json"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

func TestInfoListsTheChiefSessions(t *testing.T) {
	h := startChief(t)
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
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &snap))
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
	require.NoError(t, json.Unmarshal(ev.Data, &inst))
	return inst
}

func TestTheInstanceModelCarriesNoProviderOptions(t *testing.T) {
	h := start(t, false)
	large := h.f.Config.Config().Models[config.SelectedModelTypeLarge]
	large.ProviderOptions = map[string]any{"api_token": "secret-option"}
	h.f.Config.Config().Models[config.SelectedModelTypeLarge] = large
	provider, _ := h.f.Config.Config().Providers.Get("anthropic")
	provider.Models[0].Options.ProviderOptions = map[string]any{"token": "secret-option"}
	h.f.Config.Config().Providers.Set("anthropic", provider)
	require.NoError(t, h.f.Workspace.UpdateAgentModel(t.Context()))

	var raw json.RawMessage
	_, err := h.client("agent").Call(t.Context(), "instance.get", nil, &raw)
	require.NoError(t, err)

	require.Contains(t, string(raw), "claude-local")
	require.NotContains(t, string(raw), "secret-option")
}
