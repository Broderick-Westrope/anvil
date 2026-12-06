package agent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
	require.Equal(t, 1, reports, "the wait is reported once, not on every probe")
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
		require.NoError(t, err, "a steer ends the wait so it can be delivered")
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
