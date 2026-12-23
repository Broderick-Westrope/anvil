package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
)

func TestClassifySubagentFailure(t *testing.T) {
	t.Parallel()

	wrap := func(err error) error { return fmt.Errorf("stream step: %w", fmt.Errorf("agent: %w", err)) }
	provider := func(status int) error {
		return wrap(&fantasy.ProviderError{StatusCode: status, Title: fantasy.ErrorTitleForStatusCode(status)})
	}

	tests := map[string]struct {
		cancelCall bool
		err        error
		retry      bool
	}{
		"1 call cancelled":                    {cancelCall: true, err: provider(503), retry: false},
		"2 local persistence":                 {err: wrap(fmt.Errorf("save message: %w", errLocalPersistence)), retry: false},
		"4 bad request":                       {err: provider(400), retry: false},
		"4 forbidden":                         {err: provider(403), retry: false},
		"4 not found":                         {err: provider(404), retry: false},
		"4 too large":                         {err: provider(413), retry: false},
		"4 unprocessable":                     {err: provider(422), retry: false},
		"4 context length":                    {err: wrap(&fantasy.ProviderError{StatusCode: 503, ContextTooLargeErr: true}), retry: false},
		"4 non-401 auth error":                {err: wrap(&fantasy.ProviderError{StatusCode: 403, AuthError: true}), retry: false},
		"4 bad request caused by EOF":         {err: wrap(&fantasy.ProviderError{StatusCode: 400, Cause: io.ErrUnexpectedEOF}), retry: false},
		"5 persistent 401":                    {err: provider(401), retry: true},
		"6 overloaded":                        {err: provider(529), retry: true},
		"6 service unavailable":               {err: provider(503), retry: true},
		"6 rate limited":                      {err: provider(429), retry: true},
		"6 request timeout status":            {err: provider(408), retry: true},
		"6 conflict":                          {err: provider(409), retry: true},
		"6 transient stream error":            {err: wrap(&fantasy.ProviderError{TransientError: true, Title: "overloaded_error"}), retry: true},
		"7 unexpected EOF":                    {err: wrap(io.ErrUnexpectedEOF), retry: true},
		"7 connection reset":                  {err: wrap(syscall.ECONNRESET), retry: true},
		"7 http2 stream reset":                {err: wrap(http2.StreamError{StreamID: 3, Code: http2.ErrCodeInternal}), retry: true},
		"7 http2 connection lost":             {err: wrap(errors.New("http2: client connection lost")), retry: true},
		"7 http2 goaway":                      {err: wrap(errors.New("http2: server sent GOAWAY and closed the connection")), retry: true},
		"7 request timeout, call still alive": {err: wrap(context.DeadlineExceeded), retry: true},
		"7 provider error caused by a reset":  {err: wrap(&fantasy.ProviderError{Cause: syscall.ECONNRESET}), retry: true},
		"8 unknown provider status":           {err: provider(418), retry: false},
		"8 anything else":                     {err: wrap(errors.New("boom")), retry: false},
		"8 cancelled attempt, call alive":     {err: wrap(context.Canceled), retry: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelCall {
				cancel()
			}
			retry, reason := classifyRunFailure(ctx, tc.err)
			require.Equal(t, tc.retry, retry)
			if retry {
				require.NotEmpty(t, reason)
			}
		})
	}
}

func TestNetworkFailuresAreResumedWithTheirReason(t *testing.T) {
	t.Parallel()

	dial := func(err error) error {
		return fmt.Errorf("retry error: %w", &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: err}})
	}
	tests := map[string]struct {
		err    error
		reason string
	}{
		"refused":          {err: dial(syscall.ECONNREFUSED), reason: "connection refused"},
		"network down":     {err: dial(syscall.ENETDOWN), reason: "network unreachable"},
		"net unreachable":  {err: dial(syscall.ENETUNREACH), reason: "network unreachable"},
		"host unreachable": {err: dial(syscall.EHOSTUNREACH), reason: "network unreachable"},
		"broken pipe":      {err: dial(syscall.EPIPE), reason: "connection reset"},
		"aborted":          {err: dial(syscall.ECONNABORTED), reason: "connection reset"},
		"no such host": {
			err:    fmt.Errorf("retry error: %w", &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "api.anthropic.com", IsNotFound: true}}),
			reason: "DNS lookup failed",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			retry, reason := classifyRunFailure(t.Context(), tc.err)
			require.True(t, retry)
			require.Equal(t, tc.reason, reason)
		})
	}
}

func TestSubagentFailureReasonNamesTheStatus(t *testing.T) {
	t.Parallel()
	_, reason := classifyRunFailure(t.Context(), fmt.Errorf("x: %w", &fantasy.ProviderError{StatusCode: 503, Title: "overloaded"}))
	require.Equal(t, "503 overloaded", reason)
}

func TestSubagentRetryDelayHonoursALongerProviderHint(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		base time.Duration
		want time.Duration
	}{
		"no hint":                         {err: io.ErrUnexpectedEOF, base: 5 * time.Second, want: 5 * time.Second},
		"shorter hint":                    {err: &fantasy.ProviderError{StatusCode: 429, ResponseHeaders: map[string]string{"retry-after": "2"}}, base: 5 * time.Second, want: 5 * time.Second},
		"longer hint":                     {err: &fantasy.ProviderError{StatusCode: 429, ResponseHeaders: map[string]string{"retry-after": "12"}}, base: 5 * time.Second, want: 12 * time.Second},
		"longer ms hint":                  {err: &fantasy.ProviderError{StatusCode: 429, ResponseHeaders: map[string]string{"retry-after-ms": "7500"}}, base: 5 * time.Second, want: 7500 * time.Millisecond},
		"unparseable hint":                {err: &fantasy.ProviderError{StatusCode: 429, ResponseHeaders: map[string]string{"retry-after": "soon"}}, base: 5 * time.Second, want: 5 * time.Second},
		"a long base wait":                {err: &fantasy.ProviderError{StatusCode: 529}, base: 10 * time.Minute, want: 10 * time.Minute},
		"a capped hint under a long base": {err: &fantasy.ProviderError{StatusCode: 429, ResponseHeaders: map[string]string{"retry-after": "3600"}}, base: 5 * time.Minute, want: 5 * time.Minute},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, withProviderHint(fmt.Errorf("w: %w", tc.err), tc.base))
		})
	}
}

func TestSubagentRetryDelayReadsAnHTTPDateHint(t *testing.T) {
	t.Parallel()
	at := time.Now().Add(20 * time.Second).UTC().Format(http.TimeFormat)
	err := &fantasy.ProviderError{StatusCode: 503, ResponseHeaders: map[string]string{"retry-after": at}}
	got := withProviderHint(err, 5*time.Second)
	require.Greater(t, got, 15*time.Second)
	require.LessOrEqual(t, got, 20*time.Second)
}

func TestLocalPersistenceMarksOnlyRealFailures(t *testing.T) {
	t.Parallel()
	live := t.Context()
	cancelled, cancel := context.WithCancelCause(t.Context())
	cancel(errSubagentInterrupted)

	require.ErrorIs(t, localPersistence(live, errors.New("disk full")), errLocalPersistence)
	require.NotErrorIs(t, localPersistence(cancelled, context.Canceled), errLocalPersistence,
		"a write cut off by an interrupt is a cancellation, not a persistence failure")
	require.NoError(t, localPersistence(live, nil))
	require.Equal(t, "disk full", localPersistence(live, errors.New("disk full")).Error())
}

func TestLocalPersistenceStillMarksAStorageFailureThatRacedACancel(t *testing.T) {
	t.Parallel()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, localPersistence(cancelled, errors.New("disk full")), errLocalPersistence)
}

func TestSubagentRetryDelayCapsTheProviderHint(t *testing.T) {
	t.Parallel()
	err := &fantasy.ProviderError{StatusCode: 429, ResponseHeaders: map[string]string{"retry-after": "3600"}}
	require.Equal(t, maxRetryDelay, withProviderHint(err, 5*time.Second))
}

func TestSubagentRetryDelaySurvivesAbsurdHints(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"huge seconds": "1e300",
		"infinite":     "Inf",
	}
	for name, hint := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := &fantasy.ProviderError{StatusCode: 429, ResponseHeaders: map[string]string{"retry-after": hint, "retry-after-ms": hint}}
			require.Equal(t, maxRetryDelay, withProviderHint(err, 5*time.Second))
		})
	}
}

func TestSubagentRetryHintFallsBackAndIgnoresNaN(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		headers map[string]string
		want    time.Duration
	}{
		"bad ms falls back to seconds": {headers: map[string]string{"retry-after-ms": "soon", "retry-after": "12"}, want: 12 * time.Second},
		"NaN is no hint":               {headers: map[string]string{"retry-after": "NaN"}, want: 5 * time.Second},
		"negative is no hint":          {headers: map[string]string{"retry-after": "-30"}, want: 5 * time.Second},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := &fantasy.ProviderError{StatusCode: 429, ResponseHeaders: tc.headers}
			require.Equal(t, tc.want, withProviderHint(err, 5*time.Second))
		})
	}
}

func TestResumeAfterTransientFailures(t *testing.T) {
	t.Parallel()

	unauthorized := &fantasy.ProviderError{StatusCode: http.StatusUnauthorized, Title: "unauthorized"}
	badRequest := &fantasy.ProviderError{StatusCode: http.StatusBadRequest, Title: "bad request"}
	retryInjection := func(attempt int) []message.InjectionContent {
		return []message.InjectionContent{{
			Source: message.InjectionSourceHarness, Kind: message.InjectionKindRetry, Text: transientContinueText,
			Attempt: attempt, MaxAttempts: maxTransientResumes, Reason: "503 overloaded",
		}}
	}
	type outcome struct {
		accept bool
		err    error
	}
	tests := map[string]struct {
		accepted      bool
		summaryFailed bool
		err           error
		outcomes      []outcome
		wantCalls     []SessionAgentCall
		wantErr       error
	}{
		"a saved turn continues with a harness message": {
			accepted:  true,
			err:       overloaded(),
			outcomes:  []outcome{{accept: true}},
			wantCalls: []SessionAgentCall{{Injections: retryInjection(1)}},
		},
		"a prompt that was never saved is sent again": {
			err:       overloaded(),
			outcomes:  []outcome{{accept: true}},
			wantCalls: []SessionAgentCall{{Prompt: "hi", Attachments: []message.Attachment{{FileName: "a.txt"}}}},
		},
		"a harness message that was never saved is sent again as the next attempt": {
			accepted:  true,
			err:       overloaded(),
			outcomes:  []outcome{{err: overloaded()}, {accept: true}},
			wantCalls: []SessionAgentCall{{Injections: retryInjection(1)}, {Injections: retryInjection(2)}},
		},
		"it gives up after the last resume": {
			accepted: true,
			err:      overloaded(),
			outcomes: []outcome{
				{accept: true, err: overloaded()},
				{accept: true, err: overloaded()},
				{accept: true, err: overloaded()},
				{accept: true, err: overloaded()},
				{accept: true, err: overloaded()},
			},
			wantCalls: []SessionAgentCall{
				{Injections: retryInjection(1)},
				{Injections: retryInjection(2)},
				{Injections: retryInjection(3)},
				{Injections: retryInjection(4)},
				{Injections: retryInjection(5)},
			},
			wantErr: overloaded(),
		},
		"a permanent failure isn't resumed": {
			accepted: true,
			err:      badRequest,
			wantErr:  badRequest,
		},
		"an unauthorized failure is left to the token refresh": {
			accepted: true,
			err:      unauthorized,
			wantErr:  unauthorized,
		},
		"a failed summary isn't resumed": {
			accepted:      true,
			summaryFailed: true,
			err:           overloaded(),
			wantErr:       overloaded(),
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
			first := SessionAgentCall{
				Prompt: "hi", Attachments: []message.Attachment{{FileName: "a.txt"}},
				state: &runState{summaryFailed: tc.summaryFailed},
			}
			if tc.accepted {
				first.state.acceptedUserID = "u1"
			}
			var calls []SessionAgentCall
			run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
				if tc.accepted {
					require.NotSame(t, first.state, call.state, "a resumed turn starts from the session's leaf")
				} else {
					require.Same(t, first.state, call.state, "an unsaved prompt keeps its run state")
				}
				got := tc.outcomes[len(calls)]
				calls = append(calls, SessionAgentCall{Prompt: call.Prompt, Attachments: call.Attachments, Injections: call.Injections})
				if got.accept {
					call.state.acceptedUserID = "u2"
				}
				if got.err != nil {
					return nil, got.err
				}
				return agentResultWithText("done"), nil
			}

			result, err := c.resumeAfterTransientFailures(t.Context(), first, nil, tc.err, run, nil)

			require.Equal(t, tc.wantCalls, calls)
			if tc.wantErr != nil {
				require.Equal(t, tc.wantErr, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "done", result.Response.Content.Text())
		})
	}
}

func TestResumeAfterTransientFailuresStopsWaitingWhenCancelled(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Hour}}
	ctx, cancel := context.WithCancel(t.Context())
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	done := make(chan error, 1)
	go func() {
		_, err := c.resumeAfterTransientFailures(ctx, first, nil, overloaded(), func(SessionAgentCall) (*fantasy.AgentResult, error) {
			t.Error("a cancelled turn must not be resumed")
			return nil, nil
		}, nil)
		done <- err
	}()

	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled, "a cancelled wait isn't the run's failure, so it isn't reported as one")
		require.ErrorContains(t, err, "overloaded")
	case <-time.After(10 * time.Second):
		t.Fatal("the backoff wait didn't end on cancel")
	}
}

func TestRunResumesTheTurnAfterATransientFailure(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	c.retryDelays = []time.Duration{time.Millisecond}
	var calls []SessionAgentCall
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls = append(calls, call)
		if len(calls) == 1 {
			call.state.acceptedUserID = "u1"
			return nil, overloaded()
		}
		return agentResultWithText("done"), nil
	}))

	result, err := c.Run(t.Context(), "s", "hi")

	require.NoError(t, err)
	require.Equal(t, "done", result.Response.Content.Text())
	require.Len(t, calls, 2)
	require.Equal(t, "hi", calls[0].Prompt)
	require.Empty(t, calls[1].Prompt)
	require.Equal(t, "s", calls[1].SessionID)
	require.Equal(t, calls[0].MaxOutputTokens, calls[1].MaxOutputTokens)
	require.Equal(t, message.InjectionKindRetry, calls[1].Injections[0].Kind)
}

func unreachable() error {
	return fmt.Errorf("stream: %w", &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ENETUNREACH}})
}

func TestResumeAfterAWaitForTheNetworkIsFree(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	var waits int
	netWait := func(context.Context, error) (time.Duration, error) {
		waits++
		return time.Hour, nil
	}
	var calls []SessionAgentCall
	run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls = append(calls, call)
		call.state.acceptedUserID = "u2"
		if len(calls) < 4 {
			return nil, unreachable()
		}
		return agentResultWithText("done"), nil
	}

	result, err := c.resumeAfterTransientFailures(t.Context(), first, nil, unreachable(), run, netWait)

	require.NoError(t, err)
	require.Equal(t, "done", result.Response.Content.Text())
	require.Len(t, calls, 4, "resumes after waiting for the network don't use up the budget")
	require.Equal(t, 4, waits)
	require.Equal(t, []message.InjectionContent{{
		Source: message.InjectionSourceHarness, Kind: message.InjectionKindRetry, Text: transientContinueText,
		Reason: "network unreachable, after waiting 1h0m0s for the network",
	}}, calls[0].Injections)
}

func TestNetworkFailureWithTheNetworkUpUsesTheBudget(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	netWait := func(context.Context, error) (time.Duration, error) { return 0, nil }
	var runs int
	run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
		runs++
		call.state.acceptedUserID = "u2"
		return nil, unreachable()
	}

	_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, unreachable(), run, netWait)

	require.Equal(t, unreachable(), err)
	require.Equal(t, maxTransientResumes, runs)
}

func TestCancelWhileWaitingForTheNetworkEndsTheTurn(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	netWait := func(context.Context, error) (time.Duration, error) { return time.Minute, context.Canceled }
	run := func(SessionAgentCall) (*fantasy.AgentResult, error) {
		t.Error("a turn cancelled while waiting for the network must not resume")
		return nil, nil
	}

	_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, unreachable(), run, netWait)

	require.ErrorIs(t, err, context.Canceled)
}

func TestProviderFailuresDontWaitForTheNetwork(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	netWait := func(context.Context, error) (time.Duration, error) {
		t.Error("an overloaded provider is reachable; there's no network to wait for")
		return 0, nil
	}
	run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("done"), nil
	}

	_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, overloaded(), run, netWait)

	require.NoError(t, err)
}

func TestRunWaitsOutANetworkOutageAndSaysSo(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	providerCfg, ok := c.cfg.Config().Providers.Get(reloadTestProvider)
	require.True(t, ok)
	providerCfg.BaseURL = "https://provider.test/v1"
	c.cfg.Config().Providers.Set(reloadTestProvider, providerCfg)
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	events := broker.Subscribe(t.Context())
	c.notify = broker
	c.retryDelays = []time.Duration{time.Hour}
	c.networkWaitDelays = []time.Duration{time.Millisecond}
	c.watched = func() bool { return true }
	var probes int
	c.probeNetwork = func(_ context.Context, endpoint string) error {
		require.Equal(t, "https://provider.test/v1", endpoint)
		probes++
		if probes%2 == 1 {
			return errors.New("no route to host")
		}
		return nil
	}
	var calls int
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls++
		call.state.acceptedUserID = "u1"
		if calls <= 3 {
			return nil, unreachable()
		}
		return agentResultWithText("done"), nil
	}))

	result, err := c.Run(t.Context(), "s", "hi")

	require.NoError(t, err)
	require.Equal(t, "done", result.Response.Content.Text())
	require.Equal(t, 4, calls)
	var got []notify.Type
	for len(got) < 6 {
		select {
		case ev := <-events:
			require.Equal(t, "s", ev.Payload.SessionID)
			got = append(got, ev.Payload.Type)
		case <-time.After(5 * time.Second):
			t.Fatalf("got only %v", got)
		}
	}
	require.Equal(t, []notify.Type{
		notify.TypeNetworkWait, notify.TypeNetworkBack, notify.TypeNetworkWait, notify.TypeNetworkBack,
		notify.TypeNetworkWait, notify.TypeNetworkBack,
	}, got, "each outage is reported, and so is its end")
}

func TestAWakeThatFailsTransientlyIsResumed(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	c.retryDelays = []time.Duration{time.Millisecond}
	var resumed []SessionAgentCall
	orch := newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		resumed = append(resumed, call)
		return agentResultWithText("done"), nil
	})
	orch.wakeFunc = func(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		require.NotNil(t, call.resume, "a wake has to be resumable, or a failed one leaves its notices unread")
		call.wake, call.state = true, &runState{}
		return call.resume(ctx, call, nil, overloaded())
	}
	c.setOrchestratorForTest(orch)

	result, err := c.RunWake(t.Context(), "s", allowWake)

	require.NoError(t, err)
	require.Equal(t, "done", result.Response.Content.Text())
	require.Len(t, resumed, 1)
	require.Equal(t, "s", resumed[0].SessionID)
	require.Empty(t, resumed[0].Prompt, "a wake has no prompt to send again")
	require.Equal(t, message.InjectionKindRetry, resumed[0].Injections[0].Kind)
	require.NotNil(t, resumed[0].resume, "a resumed run carries the hook, so its own continuation can be resumed")
}

func TestRunReportsATurnThatEndedInFailure(t *testing.T) {
	t.Parallel()
	badRequest := &fantasy.ProviderError{StatusCode: http.StatusBadRequest, Title: "bad request"}
	tests := map[string]struct {
		err        error
		cancel     bool
		wantReport bool
	}{
		"a failure is reported":           {err: badRequest, wantReport: true},
		"a cancelled turn isn't reported": {err: context.Canceled, cancel: true},
		"a turn that finished isn't":      {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			c, _ := newReloadTestCoordinator(t, env)
			broker := pubsub.NewBroker[notify.Notification]()
			t.Cleanup(broker.Shutdown)
			events := broker.Subscribe(t.Context())
			c.notify = broker
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
				if tc.cancel {
					cancel()
				}
				if tc.err != nil {
					return nil, tc.err
				}
				return agentResultWithText("done"), nil
			}))

			_, _ = c.Run(ctx, "s", "hi")

			select {
			case ev := <-events:
				require.True(t, tc.wantReport, "unexpected report %+v", ev.Payload)
				require.Equal(t, notify.TypeRunFailed, ev.Payload.Type)
				require.Equal(t, "s", ev.Payload.SessionID)
				require.Equal(t, badRequest.Error(), ev.Payload.Error)
			case <-time.After(200 * time.Millisecond):
				require.False(t, tc.wantReport, "the failure wasn't reported")
			}
		})
	}
}

func TestAnOutageAfterTheBudgetIsSpentIsStillWaitedOut(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	var waits int
	netWait := func(context.Context, error) (time.Duration, error) {
		waits++
		if waits <= maxTransientResumes {
			return 0, nil
		}
		return time.Minute, nil
	}
	var runs int
	run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
		runs++
		call.state.acceptedUserID = "u2"
		if runs <= maxTransientResumes {
			return nil, unreachable()
		}
		return agentResultWithText("done"), nil
	}

	_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, unreachable(), run, netWait)

	require.NoError(t, err)
	require.Equal(t, maxTransientResumes+1, runs)
}

func TestTheResumeBudgetOutlastsAProviderOverload(t *testing.T) {
	t.Parallel()
	var total time.Duration
	for _, delay := range defaultRetryDelays {
		total += delay
	}
	require.Equal(t, []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}, defaultRetryDelays)
	require.Equal(t, len(defaultRetryDelays), maxTransientResumes, "every resume has its own wait")
	require.GreaterOrEqual(t, total, 15*time.Minute, "overloads of several minutes are common, so the budget spans them")
}

func TestFreeResumesAreCapped(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	netWait := func(context.Context, error) (time.Duration, error) { return time.Hour, nil }
	var runs int
	run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
		runs++
		call.state.acceptedUserID = "u2"
		return nil, unreachable()
	}

	_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, unreachable(), run, netWait)

	require.Equal(t, unreachable(), err)
	require.Equal(t, maxFreeResumes+maxTransientResumes, runs)
}

func TestASteerDuringANetworkWaitIsDeliveredWithoutClaimingTheNetworkIsBack(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	netWait := func(context.Context, error) (time.Duration, error) { return time.Second, errWaitInterrupted }
	var calls []SessionAgentCall
	run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls = append(calls, call)
		return agentResultWithText("done"), nil
	}

	_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, unreachable(), run, netWait)

	require.NoError(t, err)
	require.Len(t, calls, 1)
	require.Equal(t, "network unreachable, resumed to deliver a message while waiting for the network", calls[0].Injections[0].Reason)
}

func TestTheBudgetForAnUnauthorizedSubagentStaysShort(t *testing.T) {
	t.Parallel()
	c, _, parent := newSubagentCallCoordinator(t)
	var runs atomic.Int32
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		runs.Add(1)
		return nil, fmt.Errorf("x: %w", &fantasy.ProviderError{StatusCode: http.StatusUnauthorized, Title: "unauthorized"})
	})

	resp, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))

	require.NoError(t, err)
	require.True(t, resp.IsError)
	require.Equal(t, int32(shortResumes+1), runs.Load(), "a revoked key won't come back in 18 minutes")
}

func TestAShortOutageResumesWithoutBackoff(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Hour}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	netWait := func(context.Context, error) (time.Duration, error) { return 10 * time.Second, nil }
	var calls []SessionAgentCall
	run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls = append(calls, call)
		return agentResultWithText("done"), nil
	}

	_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, unreachable(), run, netWait)

	require.NoError(t, err, "the probe saw the network go down and come back, so there's nothing to back off from")
	require.Zero(t, calls[0].Injections[0].Attempt, "a short outage is still an outage, so the resume is free")
}

func TestAQueuedPromptsFailureIsReportedOnce(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	broker := pubsub.NewBroker[notify.Notification]()
	t.Cleanup(broker.Shutdown)
	events := broker.Subscribe(t.Context())
	c.notify = broker
	badRequest := &fantasy.ProviderError{StatusCode: http.StatusBadRequest, Title: "bad request"}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, badRequest
	}))
	release, err := c.Hold(t.Context(), []string{"s"})
	require.NoError(t, err)
	_, err = c.Run(t.Context(), "s", "hi")
	require.NoError(t, err, "the prompt queues behind the hold")

	release()

	var got []notify.Type
	timeout := time.After(500 * time.Millisecond)
	for done := false; !done; {
		select {
		case ev := <-events:
			got = append(got, ev.Payload.Type)
		case <-timeout:
			done = true
		}
	}
	require.Equal(t, []notify.Type{notify.TypeRunFailed}, got)
}

func TestARefusedConnectionDoesntWaitForTheNetwork(t *testing.T) {
	t.Parallel()
	c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
	first := SessionAgentCall{Prompt: "hi", state: &runState{acceptedUserID: "u1"}}
	refused := fmt.Errorf("stream: %w", &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}})
	netWait := func(context.Context, error) (time.Duration, error) {
		t.Error("a host that refuses is reachable: a stopped local server or a wrong port won't come back on its own")
		return 0, nil
	}
	var runs int
	run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
		runs++
		call.state.acceptedUserID = "u2"
		return nil, refused
	}

	_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, refused, run, netWait)

	require.Equal(t, refused, err)
	require.Equal(t, shortResumes, runs, "a stopped local server surfaces in seconds, not 18 minutes")
}

func TestARefusedConnectionIsRecognisedOnEveryPlatform(t *testing.T) {
	t.Parallel()
	winsock := fmt.Errorf("stream: %w", &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connectex", Err: syscall.Errno(10061)}})

	require.True(t, connRefused(winsock), "Windows reports WSAECONNREFUSED, which syscall.ECONNREFUSED doesn't match there")
	require.True(t, connRefused(fmt.Errorf("x: %w", syscall.ECONNREFUSED)))
	require.False(t, connRefused(unreachable()))
	_, reason := classifyRunFailure(t.Context(), winsock)
	require.Equal(t, "connection refused", reason)
}

func TestNextResumeBacksOffOnlyWhenTheProbeDidntSeeAnOutage(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		waited      time.Duration
		free        int
		wantBackoff bool
	}{
		"network up at the first probe":      {waited: 0, wantBackoff: true},
		"an outage past the free-resume cap": {waited: time.Minute, free: maxFreeResumes},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &coordinator{}
			budget := resumeBudget{free: tc.free}
			var backedOff bool
			backoff := func(context.Context, time.Duration) error { backedOff = true; return nil }
			netWait := func(context.Context, error) (time.Duration, error) { return tc.waited, nil }

			inj, err := c.nextResume(t.Context(), unreachable(), "network unreachable", &budget, netWait, backoff)

			require.NoError(t, err)
			require.Equal(t, tc.wantBackoff, backedOff)
			require.Equal(t, 1, inj.Attempt)
		})
	}
}

func TestASteerDuringABackoffResumesAtOnce(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	var budget resumeBudget
	backoff := func(context.Context, time.Duration) error { return errWaitInterrupted }

	inj, err := c.nextResume(t.Context(), overloaded(), "503 overloaded", &budget, nil, backoff)

	require.NoError(t, err, "the steer is delivered by resuming now")
	require.Equal(t, 1, inj.Attempt)
}

func TestAResumedRunKeepsFollowingWhatStartedIt(t *testing.T) {
	t.Parallel()
	tests := map[string]SessionAgentCall{
		"a wake":                        {wake: true, state: &runState{}},
		"an accepted user message":      {Prompt: "hi", state: &runState{acceptedUserID: "u1"}},
		"a prompt that was never saved": {Prompt: "hi", state: &runState{}},
	}
	for name, first := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &coordinator{retryDelays: []time.Duration{time.Millisecond}}
			first.asked = &askedRun{}
			var got *askedRun
			// As resumer's run does, the resume is set up on a base that
			// carries no tracker of its own.
			run := func(call SessionAgentCall) (*fantasy.AgentResult, error) {
				got = withNext(SessionAgentCall{SessionID: "s"}, call).asked
				return agentResultWithText("done"), nil
			}

			_, err := c.resumeAfterTransientFailures(t.Context(), first, nil, overloaded(), run, nil)

			require.NoError(t, err)
			require.Same(t, first.asked, got, "the resume still names the run's start for the leads it starts")
		})
	}
}
