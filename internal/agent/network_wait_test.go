package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"syscall"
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
	waited, err := c.waitForNetwork(t.Context(), []string{"https://api.example.com"}, nil, func() {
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
	waited, err := c.waitForNetwork(t.Context(), []string{"https://api.example.com"}, nil, func() { reports++ })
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
	waited, err := c.waitForNetwork(t.Context(), nil, nil, nil)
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
		_, err := c.waitForNetwork(ctx, []string{"https://api.example.com"}, nil, cancel)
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
		_, err := c.waitForNetwork(t.Context(), []string{"https://api.example.com"}, interrupt, func() { interrupt <- struct{}{} })
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, errWaitInterrupted, "a steer ends the wait so it can be delivered")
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
	require.NoError(t, dialProbe(t.Context(), "http://"+addr),
		"a host that refuses is reachable, so a stopped local server ends the wait and uses the budget")
}

// connectProxy is a proxy that answers every CONNECT with status, without
// tunnelling anything, and records the targets it was asked for.
func connectProxy(t *testing.T, status string) (url string, targets <-chan string) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	asked := make(chan string, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				asked <- req.Method + " " + req.Host
				_, _ = conn.Write([]byte("HTTP/1.1 " + status + "\r\n\r\n"))
			}()
		}
	}()
	return "http://" + ln.Addr().String(), asked
}

func TestDialProbeAsksTheProxyToReachTheProvider(t *testing.T) {
	tests := map[string]struct {
		status string
		up     bool
	}{
		"the proxy reaches it":                {status: "200 Connection established", up: true},
		"the proxy is up but the net is down": {status: "502 Bad Gateway"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			proxy, targets := connectProxy(t, tc.status)
			t.Setenv("HTTPS_PROXY", proxy)
			t.Setenv("NO_PROXY", "")

			err := dialProbe(t.Context(), "https://api.example.com/v1")

			require.Equal(t, tc.up, err == nil, "a local proxy answers even while the internet behind it is gone: %v", err)
			require.Equal(t, "CONNECT api.example.com:443", <-targets)
		})
	}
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
		watched:           func() bool { return true },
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

	waited, err := c.networkWaiter("s", "https://api.example.com", nil)(t.Context(), unreachable())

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
		watched:           func() bool { return true },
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

	_, err := c.networkWaiter("s", "https://api.example.com", nil)(ctx, unreachable())

	require.ErrorIs(t, err, context.Canceled)
	got := collectTypes(t, events, 3)
	require.Equal(t, []notify.Type{notify.TypeNetworkWait, notify.TypeNetworkWait, notify.TypeNetworkWaitStopped}, got,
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

func TestFailedEndpointNamesTheHostThatFailed(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		err  error
		want string
	}{
		"a request error": {err: fmt.Errorf("stream: %w", &url.Error{Op: "Post", URL: "https://chatgpt.com/backend-api/codex/responses", Err: syscall.ECONNRESET}), want: "https://chatgpt.com"},
		"a DNS failure":   {err: fmt.Errorf("stream: %w", &net.DNSError{Err: "no such host", Name: "api.anthropic.com"}), want: "https://api.anthropic.com"},
		"a dial failure": {
			err:  &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 8443}, Err: syscall.ECONNREFUSED},
			want: "https://10.0.0.1:8443",
		},
		"a request timeout names nothing": {err: context.DeadlineExceeded, want: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, failedEndpoint(tc.err))
		})
	}
}

func TestNetworkWaiterCountsTheNetworkUpWhenEitherHostAnswers(t *testing.T) {
	t.Parallel()
	var probed []string
	c := &coordinator{
		watched: func() bool { return true },
		probeNetwork: func(_ context.Context, endpoint string) error {
			probed = append(probed, endpoint)
			if endpoint == "https://chatgpt.com" {
				return nil
			}
			return errors.New("blocked")
		},
	}
	failure := &url.Error{Op: "Post", URL: "https://chatgpt.com/backend-api", Err: syscall.ECONNRESET}

	waited, err := c.networkWaiter("s", "https://api.openai.com", nil)(t.Context(), failure)

	require.NoError(t, err)
	require.Zero(t, waited, "the host the request went to answers, whatever the config guesses")
	require.Contains(t, probed, "https://chatgpt.com")
}

func TestAHeadlessRunDoesntWaitForTheNetwork(t *testing.T) {
	t.Parallel()
	c := &coordinator{watched: func() bool { return false }}
	require.Nil(t, c.networkWaiter("s", "https://api.example.com", nil),
		"anvil run has nobody to tell it's waiting, so it fails within the budget instead")
}

func TestAnnouncedBackoffSaysHowLongBeforeTheRetry(t *testing.T) {
	t.Parallel()
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	events := broker.Subscribe(t.Context())
	c := &coordinator{notify: broker}
	var slept time.Duration
	backoff := c.announcedBackoff("s", func(_ context.Context, delay time.Duration) error {
		slept = delay
		return nil
	})

	require.NoError(t, backoff(t.Context(), 2*time.Minute))

	require.Equal(t, 2*time.Minute, slept)
	select {
	case ev := <-events:
		require.Equal(t, notify.TypeRetryWait, ev.Payload.Type)
		require.Equal(t, "s", ev.Payload.SessionID)
		require.Equal(t, 2*time.Minute, ev.Payload.Wait)
	case <-time.After(5 * time.Second):
		t.Fatal("the wait wasn't announced")
	}
}

// recordingPublisher records which path each notification took.
type recordingPublisher struct {
	mu          sync.Mutex
	lossy, sure []notify.Type
}

func (p *recordingPublisher) Publish(_ pubsub.EventType, n notify.Notification) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lossy = append(p.lossy, n.Type)
}

func (p *recordingPublisher) PublishMustDeliver(_ context.Context, _ pubsub.EventType, n notify.Notification) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sure = append(p.sure, n.Type)
}

func TestTheEndOfAWaitIsNeverDropped(t *testing.T) {
	t.Parallel()
	pub := &recordingPublisher{}
	var probes int
	c := &coordinator{
		watched:           func() bool { return true },
		notify:            pub,
		networkWaitDelays: []time.Duration{time.Millisecond},
		probeNetwork: func(context.Context, string) error {
			probes++
			if probes == 1 {
				return errors.New("down")
			}
			return nil
		},
	}

	_, err := c.networkWaiter("s", "https://api.example.com", nil)(t.Context(), unreachable())

	require.NoError(t, err)
	require.Equal(t, []notify.Type{notify.TypeNetworkWait}, pub.lossy, "repeats can be lossy")
	require.Equal(t, []notify.Type{notify.TypeNetworkBack}, pub.sure, "a dropped end would leave the warning up")
}

func TestAWaitThatDragsOnTellsTheUserOnce(t *testing.T) {
	t.Parallel()
	pub := &recordingPublisher{}
	ctx, cancel := context.WithCancel(t.Context())
	var probes int
	c := &coordinator{
		watched:           func() bool { return true },
		notify:            pub,
		networkWaitDelays: []time.Duration{time.Millisecond},
		networkStuckAfter: 5 * time.Millisecond,
		probeNetwork: func(context.Context, string) error {
			probes++
			if probes == 40 {
				cancel()
			}
			time.Sleep(time.Millisecond)
			return errors.New("down")
		},
	}

	_, _ = c.networkWaiter("s", "https://api.example.com", nil)(ctx, unreachable())

	require.Equal(t, []notify.Type{notify.TypeNetworkStuck, notify.TypeNetworkWaitStopped}, pub.sure,
		"a provider that's down while the network is up, or a wrong URL, looks the same as an outage")
}

func TestEachEndpointGetsItsOwnProbeTimeout(t *testing.T) {
	t.Parallel()
	var expired []bool
	c := &coordinator{
		probeTimeout: 20 * time.Millisecond,
		probeNetwork: func(ctx context.Context, endpoint string) error {
			if endpoint == "https://blackhole.example" {
				<-ctx.Done()
				return ctx.Err()
			}
			expired = append(expired, ctx.Err() != nil)
			return nil
		},
	}

	waited, err := c.waitForNetwork(t.Context(), []string{"https://blackhole.example", "https://api.example.com"}, nil, nil)

	require.NoError(t, err)
	require.Zero(t, waited)
	require.Equal(t, []bool{false}, expired, "a blackholed first host mustn't use up the second's time")
}

func TestACancelDuringTheFirstProbeIsntReportedAsAnOutage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var downs int
	c := &coordinator{probeNetwork: func(ctx context.Context, _ string) error {
		cancel()
		return ctx.Err()
	}}

	_, err := c.waitForNetwork(ctx, []string{"https://api.example.com"}, nil, func() { downs++ })

	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, downs, "esc on a healthy network mustn't flash a network warning")
}

func TestDialProbeDoesntAskForATunnelToAPlainHTTPEndpoint(t *testing.T) {
	proxy, targets := connectProxy(t, "403 Forbidden")
	t.Setenv("HTTP_PROXY", proxy)
	t.Setenv("NO_PROXY", "")

	require.NoError(t, dialProbe(t.Context(), "http://llm-gateway.example:8080/v1"),
		"plain HTTP goes through a proxy as a request, never a CONNECT, which many proxies refuse")
	select {
	case got := <-targets:
		t.Fatalf("the probe asked the proxy for %q", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestDialProbeCountsAnyProxyAnswerButAGatewayErrorAsUp(t *testing.T) {
	tests := map[string]struct {
		status string
		up     bool
	}{
		"needs auth":  {status: "407 Proxy Authentication Required", up: true},
		"forbidden":   {status: "403 Forbidden", up: true},
		"gateway":     {status: "502 Bad Gateway"},
		"server":      {status: "500 Internal Server Error"},
		"unavailable": {status: "503 Service Unavailable"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			proxy, _ := connectProxy(t, tc.status)
			t.Setenv("HTTPS_PROXY", proxy)
			t.Setenv("NO_PROXY", "")

			err := dialProbe(t.Context(), "https://api.example.com")

			require.Equal(t, tc.up, err == nil, "only a gateway error says the proxy can't get out: %v", err)
		})
	}
}

func TestFailedEndpointKeepsTheRequestsSchemeAndPort(t *testing.T) {
	t.Parallel()
	err := &url.Error{Op: "Post", URL: "http://ollama.lan:11434/v1/chat", Err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "ollama.lan"}}}

	require.Equal(t, "http://ollama.lan:11434", failedEndpoint(fmt.Errorf("stream: %w", err)))
}

func TestACutShortBackoffSaysSo(t *testing.T) {
	t.Parallel()
	pub := &recordingPublisher{}
	c := &coordinator{notify: pub}
	stop := errors.New("cancelled")
	backoff := c.announcedBackoff("s", func(context.Context, time.Duration) error { return stop })

	require.ErrorIs(t, backoff(t.Context(), time.Minute), stop)

	require.Equal(t, []notify.Type{notify.TypeRetryWait}, pub.lossy)
	require.Equal(t, []notify.Type{notify.TypeRetryWaitStopped}, pub.sure, "or the retry notice stays up for the whole wait")
}

func TestHostPortDefaultsThePortByScheme(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"https://api.example.com":        "api.example.com:443",
		"http://gateway.example":         "gateway.example:80",
		"socks5://proxy.example":         "proxy.example:1080",
		"socks5h://proxy.example":        "proxy.example:1080",
		"http://gateway.example:8080/v1": "gateway.example:8080",
	}
	for raw, want := range tests {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			u, err := url.Parse(raw)
			require.NoError(t, err)
			require.Equal(t, want, hostPort(u))
		})
	}
}

func TestDialProbeSendsTheProxysCredentials(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	auth := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		auth <- req.Header.Get("Proxy-Authorization")
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\n\r\n"))
	}()
	t.Setenv("HTTPS_PROXY", "http://user:secret@"+ln.Addr().String())
	t.Setenv("NO_PROXY", "")

	require.NoError(t, dialProbe(t.Context(), "https://api.example.com"))

	require.Equal(t, "Basic dXNlcjpzZWNyZXQ=", <-auth)
}

func TestAProbeWaitingOnASilentProxyEndsOnCancel(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	t.Setenv("HTTPS_PROXY", "http://"+ln.Addr().String())
	t.Setenv("NO_PROXY", "")
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)

	start := time.Now()
	require.Error(t, dialProbe(ctx, "https://api.example.com"))
	require.Less(t, time.Since(start), 5*time.Second, "esc stops the wait, even mid-probe")
}

func TestHostOfNamesTheHost(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"https://api.example.com/v1": "api.example.com",
		"https://10.0.0.1:8443":      "10.0.0.1:8443",
		"/v1":                        "/v1",
		"%zz":                        "%zz",
	}
	for endpoint, want := range tests {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, want, hostOf(endpoint))
		})
	}
}

func TestFailedEndpointSkipsARequestURLWithNoHost(t *testing.T) {
	t.Parallel()
	err := &url.Error{Op: "Post", URL: "/v1/messages", Err: &net.DNSError{Err: "no such host", Name: "api.example.com"}}

	require.Equal(t, "https://api.example.com", failedEndpoint(err))
}

func TestAgentEndpointReadsTheAgentsProvider(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c := newTestCoordinator(t, env, testProvider, config.ProviderConfig{ID: testProvider, BaseURL: "https://provider.test"})
	agent := newMockAgent(testProvider, 1000, nil)

	require.Equal(t, "https://provider.test", c.agentEndpoint(agent))
	require.Empty(t, (&coordinator{}).agentEndpoint(agent), "without config there's nothing to probe")
}

func TestABackoffThatRanItsCourseSaysNothingMore(t *testing.T) {
	t.Parallel()
	pub := &recordingPublisher{}
	c := &coordinator{notify: pub}
	backoff := c.announcedBackoff("s", func(context.Context, time.Duration) error { return nil })

	require.NoError(t, backoff(t.Context(), time.Millisecond))

	require.Empty(t, pub.sure, "the notice expires on its own when the wait is over")
}

func TestTheProbeDelaysDoubleUpToAMinute(t *testing.T) {
	t.Parallel()
	require.Equal(t, []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute}, defaultNetworkWaitDelays)
}
