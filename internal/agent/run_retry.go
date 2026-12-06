package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/message"
)

// errLocalPersistence marks a subagent failure that came from saving to the
// local database rather than from the provider. Retrying can't fix it.
var errLocalPersistence = errors.New("local persistence")

// maxTransientResumes is how many times a run, a top-level turn or one
// task call, is resumed after transient failures, one per entry in
// defaultRetryDelays. Fantasy has already retried each step by the time a
// failure ends a run, so the resumes are widely spaced: together they span
// a provider overload of several minutes, so nobody away from the laptop
// comes back to a turn that gave up on one.
const maxTransientResumes = 5

// defaultRetryDelays are the waits before each automatic resume.
var defaultRetryDelays = []time.Duration{
	5 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute,
}

// transientContinueText is the harness's message to a run resumed after a
// transient failure.
const transientContinueText = "Your previous attempt stopped because of a transient error. Continue where you left off."

// permanentProviderStatuses are HTTP statuses a provider returns for a
// request that will fail the same way however often it's sent.
var permanentProviderStatuses = map[int]bool{
	http.StatusBadRequest:            true,
	http.StatusForbidden:             true,
	http.StatusNotFound:              true,
	http.StatusRequestEntityTooLarge: true,
	http.StatusUnprocessableEntity:   true,
}

// classifyRunFailure decides whether a run that ended with err should be
// resumed automatically, and if so names the failure for the harness
// message. The rules are checked in order and the first match wins; callCtx
// is the context of the task call or turn. The order is load-bearing: a tool or
// a 400 can wrap a network error, and neither is worth retrying. A run that
// finished without text isn't a failure here at all, so it's never
// retried either.
func classifyRunFailure(callCtx context.Context, err error) (retry bool, reason string) {
	if callCtx.Err() != nil {
		return false, ""
	}
	var toolErr *fantasy.ToolExecutionError
	if errors.As(err, &toolErr) || errors.Is(err, errLocalPersistence) {
		return false, ""
	}
	var providerErr *fantasy.ProviderError
	if errors.As(err, &providerErr) {
		return classifyProviderError(providerErr)
	}
	if reason := networkFailure(err); reason != "" {
		return true, reason
	}
	return false, ""
}

func classifyProviderError(err *fantasy.ProviderError) (retry bool, reason string) {
	unauthorized := err.StatusCode == http.StatusUnauthorized
	if permanentProviderStatuses[err.StatusCode] || err.IsContextTooLarge() || (err.AuthError && !unauthorized) {
		return false, ""
	}
	if unauthorized || err.IsRetryable() {
		return true, providerFailureReason(err)
	}
	if reason := networkFailure(err.Cause); reason != "" {
		return true, reason
	}
	return false, ""
}

func providerFailureReason(err *fantasy.ProviderError) string {
	title := err.Title
	if title == "" {
		title = err.Message
	}
	if err.StatusCode == 0 {
		return title
	}
	return fmt.Sprintf("%d %s", err.StatusCode, title)
}

// networkFailure names a transient network or transport failure in err, or
// returns "" when err isn't one. A machine that just woke or lost its
// network fails to look up or reach the provider for a while, so those
// count too. The call's own deadline is ruled out
// before this runs, so a deadline here is a request timeout.
func networkFailure(err error) string {
	if err == nil {
		return ""
	}
	var netErr net.Error
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected EOF"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.ECONNABORTED):
		return "connection reset"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETDOWN):
		return "network unreachable"
	case errors.As(err, new(*net.DNSError)):
		return "DNS lookup failed"
	case fantasy.IsTransportError(err):
		return "broken stream"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "request timeout"
	}
	return ""
}

// unauthorizedResumes caps the resumes after a 401, which a refreshed
// token fixes at once or a revoked key never does.
const unauthorizedResumes = 2

// maxFreeResumes caps the resumes after network outages in one run, so a
// network that keeps dropping can't resume it forever.
const maxFreeResumes = 20

// defaultMinOutage is how long the network has to be down for a resume
// after it to be free. A shorter blip, as on a flapping network, uses the
// budget like any other transient failure.
const defaultMinOutage = time.Minute

// waitsForNetwork reports whether a run that failed with err should wait
// for the network before resuming: a network failure, except a refused
// connection. A host that refuses is reachable, and a stopped local server
// or a wrong port won't come back on its own, so it uses the budget and
// then says so.
func waitsForNetwork(err error) bool {
	return networkFailure(err) != "" && !errors.Is(err, syscall.ECONNREFUSED)
}

// errNetworkWaitInterrupted ends a wait for the network early, so a steer
// can be delivered.
var errNetworkWaitInterrupted = errors.New("network wait interrupted")

// resumeBudget counts one run's resumes.
type resumeBudget struct {
	// used counts the resumes that used maxTransientResumes.
	used int
	// free counts the resumes after a network outage.
	free int
}

// nextResume waits until a run that failed transiently with err may
// resume, and returns the harness message it resumes with. After a network
// failure it first calls netWait, when set, which returns once the
// provider is reachable. A resume after an outage of at least minOutage is
// free, up to maxFreeResumes: the outage, not the run, was the problem,
// however long it lasted. So is one that delivers a steer that ended the
// wait. Any other resume waits out backoff and uses one of the run's
// maxTransientResumes, or unauthorizedResumes after a 401; when none are
// left it returns err itself, so the run ends with its own failure.
// Otherwise an error means the wait was cut short, as by a cancel.
func (c *coordinator) nextResume(
	ctx context.Context,
	err error,
	reason string,
	budget *resumeBudget,
	netWait func(context.Context, error) (time.Duration, error),
	backoff func(context.Context, time.Duration) error,
) (message.InjectionContent, error) {
	inj := message.InjectionContent{
		Source: message.InjectionSourceHarness, Kind: message.InjectionKindRetry, Text: transientContinueText,
	}
	backoffFirst := true
	if netWait != nil && waitsForNetwork(err) {
		waited, waitErr := netWait(ctx, err)
		// The probe saw the network go down and come back, so there's
		// nothing left to back off from.
		backoffFirst = waited == 0
		switch {
		case errors.Is(waitErr, errNetworkWaitInterrupted):
			inj.Reason = reason + ", resumed to deliver a message while waiting for the network"
			return inj, nil
		case waitErr != nil:
			return inj, waitErr
		case waited >= cmp.Or(c.minOutage, defaultMinOutage) && budget.free < maxFreeResumes:
			budget.free++
			slog.Warn("Resuming after the network came back", "reason", reason, "waited", waited, "error", err)
			inj.Reason = fmt.Sprintf("%s, after waiting %s for the network", reason, waited.Round(time.Second))
			return inj, nil
		}
	}
	limit := maxTransientResumes
	if c.isUnauthorized(err) {
		limit = unauthorizedResumes
	}
	if budget.used >= limit {
		return inj, err
	}
	slog.Warn("Resuming after a transient failure", "reason", reason, "error", err)
	if backoffFirst {
		if err := backoff(ctx, withProviderHint(err, c.backoffFor(budget.used))); err != nil {
			return inj, err
		}
	}
	budget.used++
	inj.Attempt, inj.MaxAttempts, inj.Reason = budget.used, limit, reason
	return inj, nil
}

// sleepCtx waits for delay, or returns ctx's error if it ends first.
func sleepCtx(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// maxRetryDelay caps a provider's retry hint, so a quota reset
// hours away can't leave a run waiting silently.
const maxRetryDelay = 2 * time.Minute

// withProviderHint returns how long to wait before resuming after err:
// base, or the provider's retry hint when it asks for longer. The cap,
// maxRetryDelay, applies to the hint, never to base.
func withProviderHint(err error, base time.Duration) time.Duration {
	var providerErr *fantasy.ProviderError
	if !errors.As(err, &providerErr) {
		return base
	}
	return max(base, retryHint(providerErr.ResponseHeaders))
}

// retryHint returns the wait a provider asks for, no longer than
// maxRetryDelay. Values are clamped before they become a
// Duration, since converting a huge float is implementation-defined.
func retryHint(headers map[string]string) time.Duration {
	limit := maxRetryDelay.Seconds()
	if ms, err := strconv.ParseFloat(headers["retry-after-ms"], 64); err == nil {
		return clampedSeconds(ms/1000, limit)
	}
	retryAfter := headers["retry-after"]
	if secs, err := strconv.ParseFloat(retryAfter, 64); err == nil {
		return clampedSeconds(secs, limit)
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return clampedSeconds(time.Until(at).Seconds(), limit)
	}
	return 0
}

// clampedSeconds converts secs to a Duration between 0 and limit seconds.
// A NaN hint is no hint.
func clampedSeconds(secs, limit float64) time.Duration {
	if math.IsNaN(secs) {
		return 0
	}
	return time.Duration(min(max(secs, 0), limit) * float64(time.Second))
}

// backoffFor returns the wait before the automatic resume that follows
// resumes earlier ones.
func (c *coordinator) backoffFor(resumes int) time.Duration {
	delays := c.retryDelays
	if delays == nil {
		delays = defaultRetryDelays
	}
	return delays[min(resumes, len(delays)-1)]
}
