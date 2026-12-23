package reload

import (
	"os"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

func resetStartup(t *testing.T) {
	t.Helper()
	reset := func() {
		startupMu.Lock()
		startupEnv, startupHandoff, startupPassed, startupToken, startupDone = nil, "", Passed{}, "", false
		startupMu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

func TestCaptureStartupEnv(t *testing.T) {
	resetStartup(t)
	t.Setenv(EnvHandoff, "/tmp/handoff.json")
	t.Setenv("ANVIL_RELOAD_TEST_BEFORE", "before")

	CaptureStartup()
	t.Setenv("ANVIL_RELOAD_TEST_AFTER", "after")

	env := StartupEnv()
	require.Contains(t, env, "ANVIL_RELOAD_TEST_BEFORE=before")
	require.NotContains(t, env, "ANVIL_RELOAD_TEST_AFTER=after")
	for _, kv := range env {
		require.NotContains(t, kv, EnvHandoff+"=")
	}
	require.Equal(t, "/tmp/handoff.json", StartupHandoffPath())
	_, set := os.LookupEnv(EnvHandoff)
	require.False(t, set)
}

func TestStartupEnvBeforeCapture(t *testing.T) {
	resetStartup(t)
	t.Setenv(EnvHandoff, "/tmp/handoff.json")
	t.Setenv("ANVIL_RELOAD_TEST_LIVE", "live")

	env := StartupEnv()
	require.Contains(t, env, "ANVIL_RELOAD_TEST_LIVE=live")
	for _, kv := range env {
		require.NotContains(t, kv, EnvHandoff+"=")
	}
	require.Empty(t, StartupHandoffPath())
}

func TestStartupEnvReturnsCopy(t *testing.T) {
	resetStartup(t)
	CaptureStartup()
	env := StartupEnv()
	require.NotEmpty(t, env)
	env[0] = "MUTATED=1"
	require.NotEqual(t, "MUTATED=1", StartupEnv()[0])
}

func TestCaptureStartupTakesWhatARestartPassed(t *testing.T) {
	resetStartup(t)
	models := map[config.SelectedModelType]config.SelectedModel{
		config.SelectedModelTypeLarge: {Provider: "anthropic", Model: "claude-haiku-4-5", ReasoningEffort: "low"},
		config.SelectedModelTypeSmall: {Provider: "openai", Model: "gpt-6-luna"},
	}
	for _, kv := range PassEnv(Passed{InstanceID: "feedbeef", LockFD: 7, Models: models}) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}

	CaptureStartup()

	require.Equal(t, Passed{InstanceID: "feedbeef", LockFD: 7, Models: models}, StartupPassed())
	for _, name := range []string{EnvInstanceID, EnvLockFD, EnvModels} {
		_, set := os.LookupEnv(name)
		require.False(t, set, "%s is unset so no child inherits it", name)
		for _, kv := range StartupEnv() {
			require.NotContains(t, kv, name+"=")
		}
	}
}

func TestCaptureStartupKeepsTheResumeTokenFromChildren(t *testing.T) {
	resetStartup(t)
	require.Equal(t, StartupEnv(), ReplacementEnv(), "no token before one is inherited")
	t.Setenv(EnvResumeToken, "tidepool-token-0123456789")

	CaptureStartup()

	require.Equal(t, "tidepool-token-0123456789", StartupResumeToken())
	require.Equal(t, append(StartupEnv(), EnvResumeToken+"=tidepool-token-0123456789"), ReplacementEnv())
	_, set := os.LookupEnv(EnvResumeToken)
	require.False(t, set, "tool shells and MCP servers inherit the live environment")
	for _, kv := range StartupEnv() {
		require.NotContains(t, kv, EnvResumeToken+"=", "hosts start from StartupEnv")
	}
}

func TestCaptureStartupKeepsAPassedLockWithoutAnInstance(t *testing.T) {
	resetStartup(t)
	for _, kv := range PassEnv(Passed{LockFD: 7}) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}

	CaptureStartup()

	require.Equal(t, Passed{LockFD: 7}, StartupPassed())
}

func TestCaptureStartupWithoutARestartPassesNothing(t *testing.T) {
	resetStartup(t)
	t.Setenv(EnvLockFD, "not a number")
	t.Setenv(EnvModels, "not json")

	CaptureStartup()

	require.Equal(t, Passed{}, StartupPassed())
}

func TestPassEnvLeavesOutWhatWasntChosen(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{EnvInstanceID + "=feedbeef"}, PassEnv(Passed{InstanceID: "feedbeef", Models: map[config.SelectedModelType]config.SelectedModel{}}))
}
