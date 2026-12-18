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

// reloadHost serves a fixture as host k1 whose restarts run reload, and
// returns a client of it and its data dir.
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
	t.Cleanup(func() { _ = l.Close() })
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

func TestInstanceReloadIsOnlyForHosts(t *testing.T) {
	h := start(t, false)

	_, err := h.client("tui").Call(t.Context(), "instance.reload", map[string]any{"confirmed": true}, nil)

	requireReason(t, err, api.ReasonNotImplemented)
}

func TestAHostsEndpointSaysWhenItIsRestarting(t *testing.T) {
	_, l, dataDir := reloadHost(t, nil)

	l.SetState(api.HostRestarting)

	require.Eventually(t, func() bool {
		ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
		return err == nil && ep.State == api.HostRestarting
	}, 5*time.Second, 20*time.Millisecond)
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
