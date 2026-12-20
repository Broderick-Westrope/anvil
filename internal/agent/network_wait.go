package agent

import (
	"bufio"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"golang.org/x/net/http/httpproxy"
)

// defaultNetworkWaitDelays are the waits between probes while the
// provider is unreachable. The last one repeats for as long as the
// outage lasts.
var defaultNetworkWaitDelays = []time.Duration{
	networkWaitFirstDelay, networkWaitSecondDelay, networkWaitThirdDelay, networkWaitFourthDelay, networkWaitMaxDelay,
}

// The gaps between probes double up to networkWaitMaxDelay. They're
// constants so the mutation check treats them like any other pinned
// constant.
const (
	networkWaitFirstDelay  = 5 * time.Second
	networkWaitSecondDelay = 10 * time.Second
	networkWaitThirdDelay  = 20 * time.Second
	networkWaitFourthDelay = 40 * time.Second
)

const (
	// networkWaitMaxDelay is the longest gap between probes, so a run
	// resumes within a minute of the network coming back.
	networkWaitMaxDelay = time.Minute
	// networkProbeTimeout bounds one probe of one endpoint.
	networkProbeTimeout = 10 * time.Second
	// defaultNetworkStuckAfter is how long a run waits for the network
	// before the user is told. By then it may not be an outage at all: the
	// provider may be down, or its URL wrong.
	defaultNetworkStuckAfter = 10 * time.Minute
)

// waitForNetwork returns once any of endpoints accepts a connection,
// reporting how long it waited: zero when one was reachable at the first
// probe. It calls onDown after each round of probes that all fail. A
// signal on interrupt ends the wait early with errWaitInterrupted,
// so a steer can be delivered. With no endpoints there is nothing to probe,
// and the network counts as reachable.
func (c *coordinator) waitForNetwork(ctx context.Context, endpoints []string, interrupt <-chan struct{}, onDown func()) (time.Duration, error) {
	if len(endpoints) == 0 {
		return 0, nil
	}
	probe := c.probeNetwork
	if probe == nil {
		probe = dialProbe
	}
	delays := c.networkWaitDelays
	if delays == nil {
		delays = defaultNetworkWaitDelays
	}
	// Wall-clock time, so a wait that spans a laptop sleep reports the
	// sleep too.
	start := time.Now().Round(0)
	timeout := cmp.Or(c.probeTimeout, networkProbeTimeout)
	for attempt := 0; ; attempt++ {
		up := slices.ContainsFunc(endpoints, func(endpoint string) bool {
			probeCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return probe(probeCtx, endpoint) == nil
		})
		if up {
			if attempt == 0 {
				return 0, nil
			}
			return max(time.Now().Round(0).Sub(start), time.Nanosecond), nil
		}
		if ctx.Err() != nil {
			return time.Now().Round(0).Sub(start), ctx.Err()
		}
		if onDown != nil {
			onDown()
		}
		timer := time.NewTimer(delays[min(attempt, len(delays)-1)])
		select {
		case <-ctx.Done():
			timer.Stop()
			return time.Now().Round(0).Sub(start), ctx.Err()
		case <-interrupt:
			timer.Stop()
			return time.Now().Round(0).Sub(start), errWaitInterrupted
		case <-timer.C:
		}
	}
}

// WithNetworkWait lets runs wait out network outages while watched
// reports true: someone can see the wait and stop it. Without it, as
// under anvil run, they fail within the resume budget instead.
func WithNetworkWait(watched func() bool) CoordinatorOption {
	return func(c *coordinator) { c.watched = watched }
}

// networkWaiter returns the wait for a run in sessionID whose provider is
// at endpoint. It tells the UI the session is waiting after every failed
// probe, so the warning comes back if another message replaced it, and
// tells it when the wait ends, whether the network came back or not.
//
// The wait probes both the host the failed request went to and the one
// the config names, so a wrong guess from config can't keep a run waiting
// while requests would get through. It returns nil when nobody is there to
// see the wait, as under anvil run (see WithNetworkWait), which then fails
// within its budget.
func (c *coordinator) networkWaiter(sessionID, endpoint string, interrupt <-chan struct{}) func(context.Context, error) (time.Duration, error) {
	if c.watched == nil || !c.watched() {
		return nil
	}
	return func(ctx context.Context, failure error) (time.Duration, error) {
		var endpoints []string
		for _, candidate := range []string{failedEndpoint(failure), endpoint} {
			if candidate != "" && !slices.Contains(endpoints, candidate) {
				endpoints = append(endpoints, candidate)
			}
		}
		var title string
		var since time.Time
		down, stuck := false, false
		stuckAfter := cmp.Or(c.networkStuckAfter, defaultNetworkStuckAfter)
		waited, err := c.waitForNetwork(ctx, endpoints, interrupt, func() {
			if !down {
				down, since = true, time.Now().Round(0)
				slog.Warn("Waiting for the network before resuming", "session_id", sessionID, "endpoints", endpoints)
				title = c.sessionTitle(ctx, sessionID)
			}
			n := notify.Notification{SessionID: sessionID, SessionTitle: title, Type: notify.TypeNetworkWait}
			if c.notify != nil {
				c.notify.Publish(pubsub.CreatedEvent, n)
			}
			if !stuck && !time.Now().Round(0).Before(since.Add(stuckAfter)) {
				stuck = true
				n.Type, n.Detail = notify.TypeNetworkStuck, hostOf(endpoints[0])
				c.publishSure(ctx, n)
			}
		})
		end := notify.Notification{SessionID: sessionID, SessionTitle: title, Type: notify.TypeNetworkWaitStopped}
		if err == nil {
			end.Type = notify.TypeNetworkBack
		}
		if down {
			c.publishSure(ctx, end)
		}
		return waited, err
	}
}

// announcedBackoff returns backoff, telling the UI first how long sessionID
// waits before its run is resumed. The waits run to minutes, and without
// this the session shows only a spinner.
func (c *coordinator) announcedBackoff(sessionID string, backoff func(context.Context, time.Duration) error) func(context.Context, time.Duration) error {
	return func(ctx context.Context, delay time.Duration) error {
		n := notify.Notification{SessionID: sessionID, SessionTitle: c.sessionTitle(ctx, sessionID), Type: notify.TypeRetryWait, Wait: delay}
		if c.notify != nil {
			c.notify.Publish(pubsub.CreatedEvent, n)
		}
		err := backoff(ctx, delay)
		// Ended early by a cancel or a steer, so the notice mustn't keep
		// counting down.
		if err != nil {
			n.Type = notify.TypeRetryWaitStopped
			c.publishSure(ctx, n)
		}
		return err
	}
}

// failedEndpoint returns the scheme and host the failed request in err was
// going to, or "" when err doesn't say, as for a request timeout.
func failedEndpoint(err error) string {
	// The request's URL keeps its scheme and port, so it comes first.
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if u, parseErr := url.Parse(urlErr.URL); parseErr == nil && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.Name != "" {
		return "https://" + dnsErr.Name
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Addr != nil {
		return "https://" + opErr.Addr.String()
	}
	return ""
}

// publishSure publishes n so it isn't dropped under load, when the
// publisher supports that: n ends a state the UI shows, or is the only
// word the user gets that a run needs them.
func (c *coordinator) publishSure(ctx context.Context, n notify.Notification) {
	publishSure(ctx, c.notify, n)
}

// publishSure publishes n on pub as coordinator.publishSure describes; a
// nil pub drops it.
func publishSure(ctx context.Context, pub pubsub.Publisher[notify.Notification], n notify.Notification) {
	switch pub := pub.(type) {
	case nil:
	case interface {
		PublishMustDeliver(context.Context, pubsub.EventType, notify.Notification)
	}:
		pub.PublishMustDeliver(context.WithoutCancel(ctx), pubsub.CreatedEvent, n)
	default:
		pub.Publish(pubsub.CreatedEvent, n)
	}
}

// hostOf returns endpoint's host, or endpoint itself when it has none.
func hostOf(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Host
	}
	return endpoint
}

// sessionTitle returns sessionID's title, or "" when it can't be read.
func (c *coordinator) sessionTitle(ctx context.Context, sessionID string) string {
	if c.sessions == nil {
		return ""
	}
	sess, err := c.sessions.Get(context.WithoutCancel(ctx), sessionID)
	if err != nil {
		return ""
	}
	return sess.Title
}

// defaultEndpoints are where a provider type's SDK sends requests when its
// base URL resolves to nothing.
var defaultEndpoints = map[catwalk.Type]string{
	anthropic.Name: "https://api.anthropic.com",
	openai.Name:    "https://api.openai.com",
	google.Name:    "https://generativelanguage.googleapis.com",
}

// probeEndpoint returns the URL to probe for providerCfg: its base URL with
// variables resolved, else its SDK's default, else "" when it isn't known.
// A template such as $ANTHROPIC_API_ENDPOINT is never probed as it is, or
// the probe would fail however healthy the network was.
func (c *coordinator) probeEndpoint(providerCfg config.ProviderConfig) string {
	endpoint := providerCfg.BaseURL
	if c.cfg != nil {
		resolved, err := c.cfg.Resolve(endpoint)
		if err != nil {
			return ""
		}
		endpoint = resolved
	}
	if endpoint == "" {
		return defaultEndpoints[providerCfg.Type]
	}
	if u, err := url.Parse(endpoint); err != nil || u.Hostname() == "" {
		return ""
	}
	return endpoint
}

// agentEndpoint returns the URL to probe for agent's provider.
func (c *coordinator) agentEndpoint(agent SessionAgent) string {
	if c.cfg == nil {
		return ""
	}
	providerCfg, _ := c.cfg.Config().Providers.Get(agent.Model().ModelCfg.Provider)
	return c.probeEndpoint(providerCfg)
}

// dialProbe checks that requests to endpoint can get through. Without a
// proxy, that's a TCP connection to the endpoint's host. Behind an HTTP
// proxy from the environment, an https endpoint also needs the proxy to
// CONNECT to its host, since a local proxy accepts connections even while
// the internet behind it is gone. Plain HTTP goes through a proxy as
// ordinary requests, and other proxies (HTTPS, SOCKS) only have to accept
// a connection. A refused connection counts as reachable: something
// answered, and waiting won't bring back a stopped server.
func dialProbe(ctx context.Context, endpoint string) error {
	target, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("parse endpoint: %w", err)
	}
	proxy, err := httpproxy.FromEnvironment().ProxyFunc()(target)
	if err != nil {
		return fmt.Errorf("resolve proxy: %w", err)
	}
	dialTo := target
	if proxy != nil {
		dialTo = proxy
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", hostPort(dialTo))
	if connRefused(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	if proxy == nil || proxy.Scheme != "http" || target.Scheme != "https" {
		return nil
	}
	return proxyConnect(ctx, conn, proxy, hostPort(target))
}

// proxyConnect asks the HTTP proxy on conn to tunnel to hostport. Only a
// gateway error (5xx) means the proxy can't get out; any other answer,
// even a refusal, shows the network up to the proxy works.
func proxyConnect(ctx context.Context, conn net.Conn, proxy *url.URL, hostport string) error {
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	// A cancel, such as Esc, ends a proxy that never answers at once.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: hostport}, Host: hostport, Header: http.Header{}}
	if user := proxy.User; user != nil {
		password, _ := user.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+password)))
	}
	if err := req.Write(conn); err != nil {
		return fmt.Errorf("ask proxy to connect: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return fmt.Errorf("read proxy answer: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("proxy can't reach %s: %s", hostport, resp.Status)
	}
	return nil
}

// hostPort returns u's host and port, defaulting the port by scheme.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "http":
			port = "80"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}
