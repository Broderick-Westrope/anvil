package agent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/stretchr/testify/require"
)

func TestWaitForNetworkReturnsAtOnceWhenTheProviderIsReachable(t *testing.T) {
	t.Parallel()
	c := &coordinator{probeNetwork: func(context.Context, string) error { return nil }}
	waited, err := c.waitForNetwork(t.Context(), "https://api.example.com", nil, func() {
		t.Error("nothing to report when the network is up")
	})
	require.NoError(t, err)
	require.Zero(t, waited)
}

func TestWaitForNetworkWaitsUntilTheProviderAnswers(t *testing.T) {
	t.Parallel()
	var probes int
	c := &coordinator{
		networkWaitDelays: []time.Duration{time.Millisecond},
		probeNetwork: func(_ context.Context, endpoint string) error {
			require.Equal(t, "https://api.example.com", endpoint)
			probes++
			if probes < 4 {
				return errors.New("no route to host")
			}
			return nil
		},
	}
	var reports int
	waited, err := c.waitForNetwork(t.Context(), "https://api.example.com", nil, func() { reports++ })
	require.NoError(t, err)
	require.Positive(t, waited)
	require.Equal(t, 4, probes)
	require.Equal(t, 3, reports, "every failed probe is reported")
}

func TestWaitForNetworkSkipsAnUnknownEndpoint(t *testing.T) {
	t.Parallel()
	c := &coordinator{probeNetwork: func(context.Context, string) error {
		t.Error("there's nothing to probe without an endpoint")
		return nil
	}}
	waited, err := c.waitForNetwork(t.Context(), "", nil, nil)
	require.NoError(t, err)
	require.Zero(t, waited)
}

func TestWaitForNetworkEndsWhenCancelled(t *testing.T) {
	t.Parallel()
	c := &coordinator{
		networkWaitDelays: []time.Duration{time.Hour},
		probeNetwork:      func(context.Context, string) error { return errors.New("down") },
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := c.waitForNetwork(ctx, "https://api.example.com", nil, cancel)
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(10 * time.Second):
		t.Fatal("the wait didn't end on cancel")
	}
}

func TestWaitForNetworkEndsEarlyOnInterrupt(t *testing.T) {
	t.Parallel()
	c := &coordinator{
		networkWaitDelays: []time.Duration{time.Hour},
		probeNetwork:      func(context.Context, string) error { return errors.New("down") },
	}
	interrupt := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := c.waitForNetwork(t.Context(), "https://api.example.com", interrupt, func() { interrupt <- struct{}{} })
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, errNetworkWaitInterrupted, "a steer ends the wait so it can be delivered")
	case <-time.After(10 * time.Second):
		t.Fatal("the wait didn't end on interrupt")
	}
}

func TestDialProbeReachesAListeningHost(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)

	require.NoError(t, dialProbe(t.Context(), srv.URL))

	var lc net.ListenConfig
	closed, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := closed.Addr().String()
	require.NoError(t, closed.Close())
	require.Error(t, dialProbe(t.Context(), "http://"+addr))
}

func TestDialProbeGoesThroughTheProxy(t *testing.T) {
	proxy := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(proxy.Close)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")

	require.NoError(t, dialProbe(t.Context(), "https://unreachable.invalid"),
		"behind a proxy only the proxy has to be reachable")
}

func TestProbeEndpointResolvesTheProvidersURL(t *testing.T) {
	t.Setenv("ANVIL_TEST_ENDPOINT", "https://gateway.example.com/v1")
	t.Setenv("ANVIL_TEST_UNSET_ENDPOINT", "")
	tests := map[string]struct {
		cfg  config.ProviderConfig
		want string
	}{
		"a plain URL":                    {cfg: config.ProviderConfig{BaseURL: "https://api.example.com/v1"}, want: "https://api.example.com/v1"},
		"a template that is set":         {cfg: config.ProviderConfig{BaseURL: "$ANVIL_TEST_ENDPOINT"}, want: "https://gateway.example.com/v1"},
		"anthropic's default when unset": {cfg: config.ProviderConfig{BaseURL: "$ANVIL_TEST_UNSET_ENDPOINT", Type: anthropic.Name}, want: "https://api.anthropic.com"},
		"openai's default when empty":    {cfg: config.ProviderConfig{Type: openai.Name}, want: "https://api.openai.com"},
		"gemini's default when empty":    {cfg: config.ProviderConfig{Type: google.Name}, want: "https://generativelanguage.googleapis.com"},
		"unknown when nothing is set":    {cfg: config.ProviderConfig{BaseURL: "$ANVIL_TEST_UNSET_ENDPOINT", Type: openaicompat.Name}, want: ""},
		"unknown without a host":         {cfg: config.ProviderConfig{BaseURL: "/v1"}, want: ""},
	}
	env := testEnv(t)
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			c := newTestCoordinator(t, env, "p", tc.cfg)
			require.Equal(t, tc.want, c.probeEndpoint(tc.cfg))
		})
	}
}

func TestNetworkWaiterReportsTheWaitAndTheReturn(t *testing.T) {
	t.Parallel()
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	events := broker.Subscribe(t.Context())
	var probes int
	c := &coordinator{
		notify:            broker,
		networkWaitDelays: []time.Duration{time.Millisecond},
		probeNetwork: func(context.Context, string) error {
			probes++
			if probes == 1 {
				return errors.New("down")
			}
			return nil
		},
	}

	waited, err := c.networkWaiter("s", "https://api.example.com", nil)(t.Context())

	require.NoError(t, err)
	require.Positive(t, waited)
	got := collectTypes(t, events, 2)
	require.Equal(t, []notify.Type{notify.TypeNetworkWait, notify.TypeNetworkBack}, got)
}

func TestNetworkWaiterRepeatsTheWaitAndSaysWhenItStops(t *testing.T) {
	t.Parallel()
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	events := broker.Subscribe(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	var probes int
	c := &coordinator{
		notify:            broker,
		networkWaitDelays: []time.Duration{time.Millisecond},
		probeNetwork: func(context.Context, string) error {
			probes++
			if probes == 3 {
				cancel()
			}
			return errors.New("down")
		},
	}

	_, err := c.networkWaiter("s", "https://api.example.com", nil)(ctx)

	require.ErrorIs(t, err, context.Canceled)
	got := collectTypes(t, events, 4)
	require.Equal(t, []notify.Type{notify.TypeNetworkWait, notify.TypeNetworkWait, notify.TypeNetworkWait, notify.TypeNetworkWaitStopped}, got,
		"repeating the wait keeps it on screen after another message replaces it")
}

func collectTypes(t *testing.T, events <-chan pubsub.Event[notify.Notification], n int) []notify.Type {
	t.Helper()
	var got []notify.Type
	for range n {
		select {
		case ev := <-events:
			require.Equal(t, "s", ev.Payload.SessionID)
			got = append(got, ev.Payload.Type)
		case <-time.After(5 * time.Second):
			t.Fatalf("got only %v", got)
		}
	}
	return got
}
