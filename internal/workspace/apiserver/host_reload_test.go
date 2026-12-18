package apiserver_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func reloadHost(t *testing.T, reload func(ctx context.Context) error) (*apiclient.Client, *apiserver.Listening, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	f := branchfixture.New(t)
	dataDir := t.TempDir()
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	l, err := s.ListenHost(dataDir, apiserver.HostOptions{Key: "k1", Reload: reload})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.StopServing() })
	return apiclient.New(l.Endpoint.Socket, "window"), l, dataDir
}

func TestInstanceReloadRestartsTheHost(t *testing.T) {
	reloads := make(chan struct{}, 1)
	c, _, _ := reloadHost(t, func(context.Context) error {
		reloads <- struct{}{}
		return nil
	})

	_, err := c.Call(t.Context(), "instance.reload", map[string]any{"confirmed": true}, nil)

	require.NoError(t, err)
	require.Len(t, reloads, 1)
}

func TestInstanceReloadNeedsConfirming(t *testing.T) {
	c, _, _ := reloadHost(t, func(context.Context) error {
		t.Fatal("an unconfirmed reload restarted the host")
		return nil
	})

	_, err := c.Call(t.Context(), "instance.reload", map[string]any{}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}

func TestInstanceReloadPassesOnAPreflightRefusal(t *testing.T) {
	c, _, _ := reloadHost(t, func(context.Context) error {
		return &api.Error{Reason: api.ReasonPreflightFailed, Message: "new binary failed its check: exit status 1"}
	})

	_, err := c.Call(t.Context(), "instance.reload", map[string]any{"confirmed": true}, nil)

	requireReason(t, err, api.ReasonPreflightFailed)
	require.ErrorContains(t, err, "exit status 1")
}

func TestInstanceReloadReportsOtherFailuresAsInternal(t *testing.T) {
	c, _, _ := reloadHost(t, func(context.Context) error { return errors.New("no binary on disk") })

	_, err := c.Call(t.Context(), "instance.reload", map[string]any{"confirmed": true}, nil)

	requireReason(t, err, api.ReasonInternal)
}

func TestAHostsEndpointSaysWhenItIsRestarting(t *testing.T) {
	_, l, dataDir := reloadHost(t, nil)

	l.SetState(api.HostRestarting)

	require.Eventually(t, func() bool {
		ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
		return err == nil && ep.State == api.HostRestarting
	}, 5*time.Second, 20*time.Millisecond)
}

func TestTheInstanceSaysWhileTheHostDrainsForARestart(t *testing.T) {
	c, l, _ := reloadHost(t, nil)
	events := stream(t, c, []string{api.ScopeGlobal}, "")

	l.SetState(api.HostRestarting)
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventInstanceChanged && instanceOf(t, ev).Draining })
	l.SetState(api.HostReady)
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventInstanceChanged && !instanceOf(t, ev).Draining })
}

func TestAHostThatStopsServingForARestartKeepsItsEndpointRestarting(t *testing.T) {
	c, l, dataDir := reloadHost(t, nil)
	l.SetState(api.HostRestarting)

	require.NoError(t, l.StopServing())

	ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
	require.NoError(t, err)
	require.Equal(t, api.HostRestarting, ep.State)
	_, err = c.Info(t.Context())
	require.Error(t, err, "the host stops serving")
}

func TestSettingTheStateOfNoListeningDoesNothing(t *testing.T) {
	t.Parallel()
	var l *apiserver.Listening

	require.NotPanics(t, func() { l.SetState(api.HostRestarting) })
}

func TestAServerThatIsntAHostCantReloadOrStop(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")

	_, reloadErr := c.Call(t.Context(), "instance.reload", map[string]any{"confirmed": true}, nil)
	_, stopErr := c.Call(t.Context(), "instance.stop", map[string]any{"confirmed": true}, nil)

	requireReason(t, reloadErr, api.ReasonNotImplemented)
	requireReason(t, stopErr, api.ReasonNotImplemented)
}
