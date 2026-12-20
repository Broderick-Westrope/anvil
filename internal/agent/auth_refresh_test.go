package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/stretchr/testify/require"
)

// withOAuthLogin gives the test provider an OAuth login holding token.
// The provider has no OAuth refresh, so an exchange attempt fails, which
// makes one observable.
func withOAuthLogin(token string) func(*config.ConfigStore) {
	return func(cfg *config.ConfigStore) {
		pc, _ := cfg.Config().Providers.Get(reloadTestProvider)
		pc.APIKey = token
		pc.OAuthToken = &oauth.Token{AccessToken: token, RefreshToken: "rt", ExpiresIn: 3600, ExpiresAt: time.Now().Add(time.Hour).Unix()}
		cfg.Config().Providers.Set(reloadTestProvider, pc)
	}
}

func setOAuthLogin(cfg *config.ConfigStore, token string) {
	withOAuthLogin(token)(cfg)
}

func TestASubagentBuiltBeforeAnotherSessionRefreshedIsRebuiltOnTheLiveToken(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), withOAuthLogin("at0"))
	helper, err := c.getOrBuildAgent(t.Context(), "helper", 2, "")
	require.NoError(t, err)
	require.Equal(t, "at0", helper.Model().authToken)

	setOAuthLogin(c.cfg, "at1")
	_, err = c.subAgentCall(t.Context(), helper, "s", "hi")

	require.NoError(t, err)
	require.Equal(t, "at1", helper.Model().authToken, "the old token was revoked by the refresh that made at1")
}

func TestA401ForAReplacedTokenRebuildsWithoutExchanging(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), withOAuthLogin("at0"))
	helper, err := c.getOrBuildAgent(t.Context(), "helper", 2, "")
	require.NoError(t, err)
	call, err := c.subAgentCall(t.Context(), helper, "s", "hi")
	require.NoError(t, err)
	unauthorized := &fantasy.ProviderError{StatusCode: http.StatusUnauthorized}

	setOAuthLogin(c.cfg, "at1")
	require.NoError(t, call.OnAuthRefresh(t.Context(), "at0", unauthorized), "another session already replaced at0; exchanging again would revoke at1")
	require.Equal(t, "at1", helper.Model().authToken)

	require.ErrorContains(t, call.OnAuthRefresh(t.Context(), "at1", unauthorized), "not supported", "the live token was rejected, so it exchanges (which this provider can't)")
}

func TestATurnNamesTheTokenItsFailedAttemptSent(t *testing.T) {
	t.Parallel()
	revoked := fmt.Errorf("refresh: %w", &oauth.TokenExchangeError{StatusCode: 400, Body: "invalid_grant"})
	tests := map[string]struct {
		refreshErr error
		wantLogin  bool
	}{
		"refreshed":            {},
		"a network failure":    {refreshErr: errors.New("dial tcp: i/o timeout")},
		"the login is revoked": {refreshErr: revoked, wantLogin: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var rejected []string
			state := &runState{}
			large := csync.NewValue(Model{authToken: "at0"})
			tr := &turn{a: &sessionAgent{largeModel: large}, call: SessionAgentCall{state: state, OnAuthRefresh: func(_ context.Context, token string, _ *fantasy.ProviderError) error {
				rejected = append(rejected, token)
				return tc.refreshErr
			}}}
			stream := tr.streamCall(nil, nil)
			unauthorized := &fantasy.ProviderError{StatusCode: http.StatusUnauthorized}

			stream.ModelProvider()
			err := stream.OnAuthRefresh(t.Context(), unauthorized)
			large.Set(Model{authToken: "at1"})
			stream.ModelProvider()
			_ = stream.OnAuthRefresh(t.Context(), unauthorized)

			require.Equal(t, tc.refreshErr, err)
			require.Equal(t, []string{"at0", "at1"}, rejected, "each attempt names the token it sent")
			require.Equal(t, "at1", state.sentAuthToken, "the run keeps the latest for a 401 after it ends")
			require.Equal(t, tc.wantLogin, tr.loginErr != nil)
		})
	}
}

func TestATurnWithoutAnAuthRefreshGivesFantasyNone(t *testing.T) {
	t.Parallel()
	require.Nil(t, (&turn{}).authRefresh())
}

func TestARevokedLoginIsntResumed(t *testing.T) {
	t.Parallel()
	c, _, parent := newSubagentCallCoordinator(t)
	var runs atomic.Int32
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		runs.Add(1)
		return nil, &loginRequiredError{
			cause:      &fantasy.ProviderError{StatusCode: http.StatusUnauthorized, Title: "unauthorized"},
			refreshErr: errors.New("invalid_grant"),
		}
	})

	resp, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))

	require.NoError(t, err)
	require.True(t, resp.IsError)
	require.Equal(t, int32(1), runs.Load(), "no retry can work until the user logs in again")
}

func TestALoginRequiredErrorIsNotRetriedAsA401(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	err := &loginRequiredError{cause: &fantasy.ProviderError{StatusCode: http.StatusUnauthorized}, refreshErr: errors.New("invalid_grant")}

	retry, _ := classifyRunFailure(t.Context(), err)

	require.False(t, retry)
	require.False(t, c.isUnauthorized(err), "a 401 refresh would only fail again")
	require.Contains(t, err.Error(), "invalid_grant")
}

func TestATurnsFailureSaysToLogInOnlyAfterARevokedRefresh(t *testing.T) {
	t.Parallel()
	unauthorized := &fantasy.ProviderError{StatusCode: http.StatusUnauthorized}

	require.NoError(t, (&turn{loginErr: errors.New("invalid_grant")}).withLoginFailure(nil))
	require.Equal(t, unauthorized, (&turn{}).withLoginFailure(unauthorized))
	_, ok := errors.AsType[*loginRequiredError]((&turn{loginErr: errors.New("invalid_grant")}).withLoginFailure(unauthorized))
	require.True(t, ok)
}

func TestASummarysRetryNamesTheTokenTheSummarySent(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess := newTestSession(t, env)
	toolStep := toolCallReply("call_0", "work", fantasy.Usage{InputTokens: 95, OutputTokens: 1})
	var a *sessionAgent
	model := &recordingModel{respond: func(call int) ([]fantasy.StreamPart, error) {
		switch call {
		case 0:
			return toolStep, nil
		case 1:
			// Another session refreshes while the summary is in flight.
			m := a.largeModel.Get()
			m.authToken = "at1"
			a.largeModel.Set(m)
			return nil, &fantasy.ProviderError{StatusCode: http.StatusUnauthorized}
		}
		return textReply("done", fantasy.FinishReasonStop, fantasy.Usage{InputTokens: 1, OutputTokens: 1}), nil
	}}
	a = turnAgent(env, model, "system", 100, okTool("work"))
	m := a.largeModel.Get()
	m.authToken = "at0"
	a.largeModel.Set(m)
	var rejected []string

	_, _ = a.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID, Prompt: "go", NonInteractive: true,
		retrySummary: func(_ context.Context, token string, _ error) error {
			rejected = append(rejected, token)
			return nil
		},
	})

	require.Equal(t, []string{"at0"}, rejected)
}

func TestARunWhoseLoginWasRevokedEndsAsLoginRevoked(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess := newTestSession(t, env)
	model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
		return nil, &fantasy.ProviderError{StatusCode: http.StatusUnauthorized, Title: "unauthorized"}
	}}
	a := turnAgent(env, model, "system", 100000)
	revoked := fmt.Errorf("refresh: %w", &oauth.TokenExchangeError{StatusCode: 400, Body: "invalid_grant"})

	_, err := a.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID, Prompt: "go", NonInteractive: true,
		OnAuthRefresh: func(context.Context, string, *fantasy.ProviderError) error { return revoked },
	})

	_, ok := errors.AsType[*loginRequiredError](err)
	require.True(t, ok, "got %v", err)
	msgs, listErr := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, listErr)
	finish := msgs[len(msgs)-1].FinishPart()
	require.NotNil(t, finish)
	require.Equal(t, "Login revoked", finish.Message)
}
