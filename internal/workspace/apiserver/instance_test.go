package apiserver_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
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

func TestTheInstanceCarriesTheLinkOptions(t *testing.T) {
	f := branchfixture.New(t)
	f.Config.Config().Options.Links = &config.LinksOptions{
		GitHubOwners: []string{"acme", "tally"}, LinearWorkspace: "https://linear.app/acme", LinearTeams: []string{"ENG"},
	}
	h := serveFixture(t, f, func(s *apiserver.Server) { apiserver.TreatPeersAs(s, false) }, "")

	var inst api.InstanceState
	_, err := h.client("gui").Call(t.Context(), "instance.get", nil, &inst)
	require.NoError(t, err)

	require.Equal(t, &api.Links{GitHubOwners: []string{"acme", "tally"}, LinearWorkspace: "https://linear.app/acme", LinearTeams: []string{"ENG"}}, inst.Links)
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

func TestAnUpdateReadyIsPublishedWithTheJobsARestartWouldKill(t *testing.T) {
	h := start(t, false)
	bs, err := shell.GetBackgroundShellManager().Start(h.f.Context, t.TempDir(), nil, "sleep 30", "a sleeper")
	require.NoError(t, err)
	t.Cleanup(func() { _ = shell.GetBackgroundShellManager().Kill(bs.ID()) })
	sess := createSession(t, h.client("gui"))
	id, err := shell.GetBackgroundShellManager().Publish(h.f.Context, bs.ID(), shell.PublishOptions{SessionID: sess.ID})
	require.NoError(t, err)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")

	h.s.SetUpdateReady("new-build", time.Time{})

	until(t, events, func(ev api.Event) bool {
		if ev.Type != api.EventInstanceChanged {
			return false
		}
		ready := instanceOf(t, ev).UpdateReady
		return ready != nil && ready.BuildID == "new-build" && ready.RestartAt == 0 && slices.ContainsFunc(ready.Jobs, func(j api.Job) bool { return j.ID == id })
	})
}

func TestAWithdrawnUpdateReadyLeavesTheInstance(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	h.s.SetUpdateReady("new-build", time.Time{})
	until(t, events, func(ev api.Event) bool {
		return ev.Type == api.EventInstanceChanged && instanceOf(t, ev).UpdateReady != nil
	})

	h.s.SetUpdateReady("", time.Time{})

	until(t, events, func(ev api.Event) bool {
		return ev.Type == api.EventInstanceChanged && instanceOf(t, ev).UpdateReady == nil
	})
}

func TestTheInstanceCarriesANewerRelease(t *testing.T) {
	h := start(t, false)
	apiserver.ReadUpdateAvailableWith(h.s, func() (app.UpdateAvailableMsg, bool) {
		return app.UpdateAvailableMsg{CurrentVersion: "1.0.0", LatestVersion: "1.1.0"}, true
	})

	var inst api.InstanceState
	_, err := h.client("gui").Call(t.Context(), "instance.get", nil, &inst)
	require.NoError(t, err)

	require.Equal(t, &api.UpdateAvailable{Version: "1.1.0"}, inst.UpdateAvailable)
}

func TestTheInstanceCarriesNoReleaseWhenNoneIsNewer(t *testing.T) {
	h := start(t, false)
	apiserver.ReadUpdateAvailableWith(h.s, func() (app.UpdateAvailableMsg, bool) { return app.UpdateAvailableMsg{}, false })

	var inst api.InstanceState
	_, err := h.client("gui").Call(t.Context(), "instance.get", nil, &inst)
	require.NoError(t, err)

	require.Nil(t, inst.UpdateAvailable)
}

func TestAFailedUpdateShowsOnTheInstanceUntilWithdrawn(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")

	h.s.SetUpdateFailed("bad-build", "new binary failed its check: exit status 1")

	until(t, events, func(ev api.Event) bool {
		if ev.Type != api.EventInstanceChanged {
			return false
		}
		failed := instanceOf(t, ev).UpdateFailed
		return failed != nil && *failed == api.UpdateFailed{BuildID: "bad-build", Reason: "new binary failed its check: exit status 1"}
	})
	h.s.SetUpdateFailed("", "")
	until(t, events, func(ev api.Event) bool {
		return ev.Type == api.EventInstanceChanged && instanceOf(t, ev).UpdateFailed == nil
	})
}

func TestAnUpdateReadySaysWhenTheBusyHostRestartsByItself(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	at := time.UnixMilli(time.Now().Add(5 * time.Minute).UnixMilli())

	h.s.SetUpdateReady("new-build", at)

	until(t, events, func(ev api.Event) bool {
		if ev.Type != api.EventInstanceChanged {
			return false
		}
		ready := instanceOf(t, ev).UpdateReady
		return ready != nil && ready.BuildID == "new-build" && ready.RestartAt == at.UnixMilli()
	})
}
