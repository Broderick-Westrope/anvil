package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func TestChiefCompactionDue(t *testing.T) {
	t.Parallel()
	last := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	tests := map[string]struct {
		tokens  int64
		last    time.Time
		want    time.Time
		wantDue bool
	}{
		"under the threshold":         {tokens: chiefCompactTokens - 1, last: last},
		"at the threshold":            {tokens: chiefCompactTokens, last: last, want: last.Add(chiefCompactIdle), wantDue: true},
		"no response to measure from": {tokens: chiefCompactTokens},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, due := chiefCompactionDue(tt.tokens, tt.last)
			require.Equal(t, tt.wantDue, due)
			require.Equal(t, tt.want, got)
		})
	}
	require.Equal(t, int64(120_000), int64(chiefCompactTokens))
	require.Equal(t, 5*time.Minute, chiefCompactIdle)
}

func TestAnIdleCompactionThatDidntLandHoldsBackTheNext(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	overloaded := errors.New("overloaded")
	tests := map[string]struct {
		err          error
		failures     int
		want         time.Time
		wantFailures int
	}{
		"it landed":                         {failures: 3},
		"another run held the session":      {err: ErrSessionBusy, failures: 3},
		"it gave way to the user or a lead": {err: context.Canceled, failures: 3, want: now.Add(chiefCompactIdle)},
		"it failed":                         {err: overloaded, want: now.Add(chiefCompactRetry), wantFailures: 1},
		"it failed twice in a row":          {err: overloaded, failures: 1, want: now.Add(time.Hour), wantFailures: 2},
		"it keeps failing":                  {err: overloaded, failures: 8, want: now.Add(chiefCompactRetryMax), wantFailures: 9},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, failures := compactRetryAt(tt.err, tt.failures, now)
			require.Equal(t, tt.want, got)
			require.Equal(t, tt.wantFailures, failures)
		})
	}
	require.Equal(t, 30*time.Minute, chiefCompactRetry)
	require.Equal(t, 4*time.Hour, chiefCompactRetryMax)
}

func TestTheIdleChiefCompactsOnceItsDue(t *testing.T) {
	t.Parallel()
	const (
		largeModel = "claude-compact-large"
		smallModel = "claude-compact-small"
	)
	env := testEnv(t)
	server := newRecordingAnthropicServerFor(t, largeModel, nil)
	cfg, err := config.Init(env.workingDir, "", false)
	require.NoError(t, err)
	cfg.Config().Providers.Set("anthropic", config.ProviderConfig{
		ID: "anthropic", Type: catwalk.TypeAnthropic, APIKey: "dummy-api-key", BaseURL: server.URL,
		Models: []catwalk.Model{
			{ID: largeModel, ContextWindow: 1_000_000, DefaultMaxTokens: 1024},
			{ID: smallModel, ContextWindow: 200000, DefaultMaxTokens: 1024},
		},
	})
	cfg.Config().Models = map[config.SelectedModelType]config.SelectedModel{
		config.SelectedModelTypeLarge: {Provider: "anthropic", Model: largeModel},
		config.SelectedModelTypeSmall: {Provider: "anthropic", Model: smallModel},
	}
	chief, err := env.sessions.CreateChiefSession(t.Context(), "Chief", env.workingDir)
	require.NoError(t, err)
	cfg.Overrides().ChiefSessionID = chief.ID
	other, err := env.sessions.Create(t.Context(), "Other", env.workingDir)
	require.NoError(t, err)
	coord, err := NewCoordinator(t.Context(), cfg, env.sessions, env.messages, env.permissions,
		*env.filetracker, nil, nil, nil, nil, nil, nil, env.usage)
	require.NoError(t, err)
	c := coord.(*coordinator)
	t.Cleanup(c.WaitBackgroundJobs)
	_, err = coord.Run(t.Context(), chief.ID, "hello")
	require.NoError(t, err)
	setPromptTokens := func(tokens int64) {
		sess, err := env.sessions.Get(t.Context(), chief.ID)
		require.NoError(t, err)
		sess.PromptTokens = tokens
		_, err = env.sessions.Save(t.Context(), sess)
		require.NoError(t, err)
	}
	requests := func() int { return len(server.recorded()) }
	before := requests()

	setPromptTokens(chiefCompactTokens - 1)
	retry, err := c.CompactWhenIdle(t.Context(), chief.ID, time.Time{})
	require.NoError(t, err)
	require.True(t, retry.IsZero(), "a small chief needs no compaction")

	setPromptTokens(chiefCompactTokens)
	retry, err = c.CompactWhenIdle(t.Context(), chief.ID, time.Time{})
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(chiefCompactIdle), retry, time.Minute, "not idle long enough yet")
	composed := time.Now().Add(time.Minute)
	retry, err = c.CompactWhenIdle(t.Context(), chief.ID, composed)
	require.NoError(t, err)
	require.Equal(t, composed.Add(chiefCompactIdle), retry, "finishing a draft counts as activity")
	c.compactHold.Set(chief.ID, composed)
	retry, err = c.CompactWhenIdle(t.Context(), chief.ID, composed)
	require.NoError(t, err)
	require.Equal(t, composed.Add(chiefCompactIdle), retry, "a hold that ends before it's due changes nothing")
	c.compactHold.Del(chief.ID)
	retry, err = c.CompactWhenIdle(t.Context(), "tidepool-missing", time.Time{})
	require.NoError(t, err)
	require.True(t, retry.IsZero(), "a session that isn't the chief's isn't even loaded")
	retry, err = c.CompactWhenIdle(t.Context(), other.ID, time.Time{})
	require.NoError(t, err)
	require.True(t, retry.IsZero(), "only the chief compacts when idle")
	require.Equal(t, before, requests())

	c.now = func() time.Time { return time.Now().Add(chiefCompactIdle) }
	heldTo := c.now().Add(time.Minute)
	c.compactHold.Set(chief.ID, heldTo)
	retry, err = c.CompactWhenIdle(t.Context(), chief.ID, time.Time{})
	require.NoError(t, err)
	require.Equal(t, heldTo, retry, "a compaction that didn't land holds back the next")
	c.compactHold.Set(chief.ID, c.now().Add(-time.Hour))
	retry, err = c.CompactWhenIdle(t.Context(), chief.ID, time.Time{})
	require.NoError(t, err)
	require.True(t, retry.IsZero())
	_, held := c.compactHold.Get(chief.ID)
	require.False(t, held, "a compaction that landed clears its hold")
	bodies := server.recorded()
	require.Len(t, bodies, before+1)
	require.Contains(t, string(bodies[len(bodies)-1]), "compaction_request")

	msgs, err := env.messages.List(t.Context(), chief.ID)
	require.NoError(t, err)
	var compactions []message.CompactionContent
	for _, msg := range msgs {
		for _, part := range msg.Parts {
			if cc, ok := part.(message.CompactionContent); ok {
				compactions = append(compactions, cc)
			}
		}
	}
	require.Len(t, compactions, 1)
	require.Equal(t, chiefCompactTokens, compactions[0].TokensBefore, "the size before is the last prompt's")
	sess, err := env.sessions.Get(t.Context(), chief.ID)
	require.NoError(t, err)
	require.Zero(t, sess.PromptTokens)
}
