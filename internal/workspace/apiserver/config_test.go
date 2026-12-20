package apiserver_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

func fixtureSecrets(t *testing.T, h *harness) []string {
	t.Helper()
	cfg := h.f.Config.Config()
	pc, ok := cfg.Providers.Get("anthropic")
	require.True(t, ok)
	pc.OAuthToken = &oauth.Token{AccessToken: "secret-oauth-access", RefreshToken: "secret-oauth-refresh", IDToken: "secret-oauth-id"}
	pc.ExtraHeaders = map[string]string{"X-Key": "secret-extra-header"}
	cfg.Providers.Set("anthropic", pc)
	cfg.MCP = config.MCPs{"svc": {
		Type: config.MCPHttp, URL: "http://127.0.0.1:1/mcp", LazyDescription: "A service",
		Headers: map[string]string{"Authorization": "secret-mcp-header"}, Env: map[string]string{"TOKEN": "secret-mcp-env"},
		ClientSecret: "secret-mcp-client",
	}}
	cfg.LSP = config.LSPs{"gopls": {Command: "gopls", Env: map[string]string{"K": "secret-lsp-env"}}}
	cfg.Tools.WebSearch.APIKey = "secret-web-search"
	cfg.Tools.Fetch.GitHubToken = "secret-github-token"
	return []string{
		"local-key", "secret-oauth-access", "secret-oauth-refresh", "secret-oauth-id", "secret-extra-header",
		"secret-mcp-header", "secret-mcp-env", "secret-mcp-client", "secret-lsp-env", "secret-web-search", "secret-github-token",
	}
}

func TestConfigGetSendsNoSecrets(t *testing.T) {
	h := start(t, false)
	secrets := fixtureSecrets(t, h)

	var raw json.RawMessage
	_, err := h.client("gui").Call(t.Context(), "config.get", nil, &raw)
	require.NoError(t, err)

	for _, secret := range secrets {
		require.NotContains(t, string(raw), secret)
	}
	var got api.Config
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Len(t, got.Providers, 1)
	require.Equal(t, "anthropic", got.Providers[0].ID)
	require.True(t, got.Providers[0].HasCredential)
	require.True(t, got.Providers[0].APIKeySet)
	require.True(t, got.Providers[0].SignedIn)
	require.Equal(t, "claude-local", got.Providers[0].Models[0].ID)
	require.Len(t, got.MCP, 1)
	require.Equal(t, "svc", got.MCP[0].Name)
	require.Equal(t, "A service", got.MCP[0].LazyDescription)
	require.True(t, got.MCP[0].HasCredential)
	require.True(t, got.IsConfigured)
	require.Equal(t, api.SelectedModel{Provider: "anthropic", Model: "claude-local"}, got.Models["large"])
}

func TestConfigGetIsOpenToAgents(t *testing.T) {
	h := start(t, true)

	_, err := h.client("agent").Call(t.Context(), "config.get", nil, &api.Config{})

	require.NoError(t, err)
}

func TestAttachedConfigIsTheServersProjection(t *testing.T) {
	h := start(t, false)
	fixtureSecrets(t, h)
	w := attach(t, h)

	cfg := w.Config()

	pc, ok := cfg.Providers.Get("anthropic")
	require.True(t, ok)
	require.NotEqual(t, "local-key", pc.APIKey)
	require.NotNil(t, pc.OAuthToken)
	require.Empty(t, pc.OAuthToken.AccessToken)
	require.Empty(t, pc.ExtraHeaders)
	require.True(t, pc.HasAPIKey(w.Resolver()))
	require.Equal(t, "claude-local", cfg.GetModelByType(config.SelectedModelTypeLarge).ID)
	require.True(t, cfg.IsConfigured())
	require.Equal(t, []string{"svc"}, mcpNames(cfg))
	require.Empty(t, cfg.MCP["svc"].Headers)
	require.NotNil(t, cfg.Options.TUI)
	require.Equal(t, config.BranchSummaryAsk, cfg.Options.BranchSummaryOffer())
}

func TestAttachedResolverAsksTheServerWhetherAKeyResolves(t *testing.T) {
	h := start(t, false)
	pc, _ := h.f.Config.Config().Providers.Get("anthropic")
	pc.APIKey = "$ANVIL_TEST_UNSET_KEY"
	h.f.Config.Config().Providers.Set("anthropic", pc)
	w := attach(t, h)

	got, _ := w.Config().Providers.Get("anthropic")

	require.False(t, got.HasAPIKey(w.Resolver()))
}

func mcpNames(cfg *config.Config) []string {
	var names []string
	for _, m := range cfg.MCP.Sorted() {
		names = append(names, m.Name)
	}
	return names
}

func TestConfigSetRefusesKeysOffTheAllowList(t *testing.T) {
	h := start(t, false)
	keys := map[string]string{
		"provider credential":   "providers.anthropic.api_key",
		"provider headers":      "providers.anthropic.extra_headers",
		"other option":          "options.debug",
		"dotted provider ID":    "providers.a.b.auth_mode",
		"wildcard provider ID":  "providers.*.auth_mode",
		"past auth mode":        "providers.anthropic.auth_mode.extra",
		"unknown model type":    "recent_models.huge",
		"mcp headers":           "mcp.svc.headers",
		"selected model":        "models.large",
		"whole recent models":   "recent_models",
		"prefix of allowed key": "options.tui",
		"suffix of allowed key": "options.tui.mouse.extra",
		"empty":                 "",
	}
	for name, key := range keys {
		t.Run(name, func(t *testing.T) {
			_, err := h.client("tui").Call(t.Context(), "config.set", map[string]any{"scope": "global", "key": key, "value": true}, nil)
			requireReason(t, err, api.ReasonForbidden)
		})
	}
}

func TestConfigSetRefusesValuesOfTheWrongType(t *testing.T) {
	h := start(t, false)
	cases := map[string]struct {
		key   string
		value any
	}{
		"bool as string":    {key: "options.tui.mouse", value: "yes"},
		"bool as null":      {key: "options.disable_notifications", value: nil},
		"unknown auth mode": {key: "providers.anthropic.auth_mode", value: "password"},
		"auth mode as bool": {key: "providers.anthropic.auth_mode", value: true},
		"models as string":  {key: "recent_models.large", value: "x"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := h.client("tui").Call(t.Context(), "config.set", map[string]any{"scope": "global", "key": tc.key, "value": tc.value}, nil)
			requireReason(t, err, api.ReasonBadRequest)
		})
	}
}

func TestConfigSetRefusesAnUnknownScope(t *testing.T) {
	h := start(t, false)

	_, err := h.client("tui").Call(t.Context(), "config.set", map[string]any{"scope": "everywhere", "key": "options.tui.mouse", "value": true}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}

func TestConfigSetWritesAndPublishesConfigChanged(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	events := stream(t, c, []string{api.ScopeProject}, "")

	var res api.ConfigWriteResult
	_, err := c.Call(t.Context(), "config.set", map[string]any{"scope": "global", "key": "options.tui.mouse", "value": false}, &res)
	require.NoError(t, err)

	require.NotNil(t, res.Config.Options.TUI.Mouse)
	require.False(t, *res.Config.Options.TUI.Mouse)
	require.False(t, *h.f.Config.Config().Options.TUI.Mouse)
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventConfigChanged })
	ev := got[len(got)-1]
	require.Equal(t, "config", ev.Key)
	require.Equal(t, api.ClassState, ev.Class)
	var published api.Config
	require.NoError(t, json.Unmarshal(ev.Data, &published))
	require.False(t, *published.Options.TUI.Mouse)
}

func TestConfigWritesNeedAPerson(t *testing.T) {
	h := start(t, true)
	methods := []string{"config.set", "model.set_preferred", "provider.set_credential", "provider.has_key", "provider.test", "config.reload", "agent.init"}
	for _, m := range methods {
		t.Run(m, func(t *testing.T) {
			_, err := h.client("agent").Call(t.Context(), m, map[string]any{}, nil)
			requireReason(t, err, api.ReasonForbidden)
		})
	}
}

func TestAttachedConfigWritesReachTheServer(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)
	recent := []config.SelectedModel{{Provider: "anthropic", Model: "claude-local", Think: true}}

	require.NoError(t, w.SetCompactMode(config.ScopeGlobal, true))
	require.NoError(t, w.SetTransparentBackground(config.ScopeGlobal, true))
	require.NoError(t, w.SetConfigField(config.ScopeGlobal, "options.tui.expand_actions", true))
	require.NoError(t, w.SetConfigField(config.ScopeGlobal, "options.disable_notifications", true))
	require.NoError(t, w.SetConfigField(config.ScopeGlobal, "recent_models.large", recent))

	for _, cfg := range []*config.Config{w.Config(), h.f.Config.Config()} {
		require.True(t, cfg.Options.TUI.CompactMode)
		require.True(t, *cfg.Options.TUI.Transparent)
		require.True(t, cfg.Options.TUI.ExpandActions)
		require.True(t, cfg.Options.DisableNotifications)
		require.Equal(t, recent, cfg.RecentModels[config.SelectedModelTypeLarge])
	}
	requireReason(t, w.SetConfigField(config.ScopeGlobal, "options.debug", true), api.ReasonForbidden)
}

func TestModelSetPreferredKeepsTheModelsProviderOptions(t *testing.T) {
	h := start(t, false)
	cfg := h.f.Config.Config()
	large := cfg.Models[config.SelectedModelTypeLarge]
	large.ProviderOptions = map[string]any{"budget": "high"}
	cfg.Models[config.SelectedModelTypeLarge] = large

	var res api.ConfigWriteResult
	_, err := h.client("tui").Call(t.Context(), "model.set_preferred", map[string]any{
		"scope": "global", "type": "large", "model": api.SelectedModel{Provider: "anthropic", Model: "claude-local", Think: true},
	}, &res)
	require.NoError(t, err)

	got := h.f.Config.Config().Models[config.SelectedModelTypeLarge]
	require.True(t, got.Think)
	require.Equal(t, map[string]any{"budget": "high"}, got.ProviderOptions)
	require.True(t, res.Config.Models["large"].Think)
	require.Empty(t, res.RebuildError)
}

func TestModelSetPreferredRefusesAnUnknownType(t *testing.T) {
	h := start(t, false)

	_, err := h.client("tui").Call(t.Context(), "model.set_preferred", map[string]any{
		"scope": "global", "type": "huge", "model": api.SelectedModel{Provider: "anthropic", Model: "claude-local"},
	}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}

func TestConfigSetRecentModelsKeepsProviderOptions(t *testing.T) {
	h := start(t, false)
	h.f.Config.Config().RecentModels = map[config.SelectedModelType][]config.SelectedModel{
		config.SelectedModelTypeLarge: {{Provider: "anthropic", Model: "claude-local", ProviderOptions: map[string]any{"budget": "high"}}},
	}

	_, err := h.client("tui").Call(t.Context(), "config.set", map[string]any{
		"scope": "global", "key": "recent_models.large", "value": []api.SelectedModel{{Provider: "anthropic", Model: "claude-local", Think: true}},
	}, nil)
	require.NoError(t, err)

	got := h.f.Config.Config().RecentModels[config.SelectedModelTypeLarge]
	require.Equal(t, []config.SelectedModel{{Provider: "anthropic", Model: "claude-local", Think: true, ProviderOptions: map[string]any{"budget": "high"}}}, got)
}

func TestAttachedModelChangeReportsTheServersRebuildError(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)

	require.NoError(t, w.UpdatePreferredModel(config.ScopeGlobal, config.SelectedModelTypeLarge, config.SelectedModel{Provider: "anthropic", Model: "missing"}))

	require.Equal(t, "missing", w.Config().Models[config.SelectedModelTypeLarge].Model)
	require.Error(t, w.UpdateAgentModel(t.Context()))
	require.NoError(t, w.UpdatePreferredModel(config.ScopeGlobal, config.SelectedModelTypeLarge, config.SelectedModel{Provider: "anthropic", Model: "claude-local"}))
	require.NoError(t, w.UpdateAgentModel(t.Context()))
}

func TestProviderSetCredentialStoresWithoutEchoing(t *testing.T) {
	cases := map[string]struct {
		params map[string]any
		check  func(t *testing.T, pc config.ProviderConfig)
	}{
		"api key": {
			params: map[string]any{"api_key": "secret-new-key"},
			check:  func(t *testing.T, pc config.ProviderConfig) { require.Equal(t, "secret-new-key", pc.APIKey) },
		},
		"oauth token": {
			params: map[string]any{"oauth_token": api.OAuthToken{AccessToken: "secret-new-key", RefreshToken: "secret-refresh", ExpiresAt: 9999999999}},
			check: func(t *testing.T, pc config.ProviderConfig) {
				require.NotNil(t, pc.OAuthToken)
				require.Equal(t, "secret-new-key", pc.OAuthToken.AccessToken)
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := start(t, false)
			params := map[string]any{"scope": "global", "provider": "anthropic"}
			for k, v := range tc.params {
				params[k] = v
			}

			var raw json.RawMessage
			_, err := h.client("tui").Call(t.Context(), "provider.set_credential", params, &raw)
			require.NoError(t, err)

			require.NotContains(t, string(raw), "secret-new-key")
			pc, ok := h.f.Config.Config().Providers.Get("anthropic")
			require.True(t, ok)
			tc.check(t, pc)
		})
	}
}

func TestProviderSetCredentialRefusesBadParams(t *testing.T) {
	h := start(t, false)
	cases := map[string]map[string]any{
		"neither":         {"scope": "global", "provider": "anthropic"},
		"both":            {"scope": "global", "provider": "anthropic", "api_key": "k", "oauth_token": api.OAuthToken{AccessToken: "a"}},
		"dotted provider": {"scope": "global", "provider": "anthropic.extra_headers", "api_key": "k"},
		"unknown scope":   {"scope": "nowhere", "provider": "anthropic", "api_key": "k"},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := h.client("tui").Call(t.Context(), "provider.set_credential", params, nil)
			requireReason(t, err, api.ReasonBadRequest)
		})
	}
}

func TestProviderTestHidesTheKeyInItsError(t *testing.T) {
	h := start(t, false)
	h.f.Config.Config().Providers.Set("gtest", config.ProviderConfig{ID: "gtest", Type: catwalk.TypeGoogle, BaseURL: "http://127.0.0.1:1", APIKey: "secret-google-key"})

	var res api.ProviderTestResult
	_, err := h.client("tui").Call(t.Context(), "provider.test", map[string]any{"provider": "gtest"}, &res)
	require.NoError(t, err)

	require.False(t, res.OK)
	require.NotEmpty(t, res.Error)
	require.NotContains(t, res.Error, "secret-google-key")
}

func TestProviderTestTriesAGivenKey(t *testing.T) {
	h := start(t, false)
	h.f.Config.Config().Providers.Set("vtest", config.ProviderConfig{ID: "vtest", Type: catwalk.TypeVercel})
	tests := map[string]struct {
		key  string
		want bool
	}{
		"valid":   {key: "vck_123", want: true},
		"invalid": {key: "nope", want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var res api.ProviderTestResult
			_, err := h.client("tui").Call(t.Context(), "provider.test", map[string]any{"provider": "vtest", "api_key": tc.key}, &res)
			require.NoError(t, err)
			require.Equal(t, tc.want, res.OK, res.Error)
		})
	}
}

func TestProviderTestRefusesAnUnknownProvider(t *testing.T) {
	h := start(t, false)

	_, err := h.client("tui").Call(t.Context(), "provider.test", map[string]any{"provider": "nobody"}, nil)

	requireReason(t, err, api.ReasonNotFound)
}

func TestAttachedSetProviderAPIKey(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)

	require.NoError(t, w.SetProviderAPIKey(config.ScopeGlobal, "anthropic", "new-key"))
	pc, _ := h.f.Config.Config().Providers.Get("anthropic")
	require.Equal(t, "new-key", pc.APIKey)

	require.NoError(t, w.SetProviderAPIKey(config.ScopeGlobal, "anthropic", &oauth.Token{AccessToken: "new-access", ExpiresAt: 9999999999}))
	pc, _ = h.f.Config.Config().Providers.Get("anthropic")
	require.Equal(t, "new-access", pc.OAuthToken.AccessToken)
	got, _ := w.Config().Providers.Get("anthropic")
	require.NotNil(t, got.OAuthToken)

	require.Error(t, w.SetProviderAPIKey(config.ScopeGlobal, "anthropic", 42))
}

func TestConfigReloadReportsErrorsAsStrings(t *testing.T) {
	h := start(t, false)
	require.NoError(t, os.WriteFile(filepath.Join(h.f.Config.WorkingDir(), "anvil.json"), []byte("{"), 0o600))

	var report api.ReloadReport
	_, err := h.client("tui").Call(t.Context(), "config.reload", nil, &report)
	require.NoError(t, err)

	require.NotEmpty(t, report.ConfigError)
}

func TestAttachedReloadConfigAndPlugins(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)
	require.False(t, w.Config().Options.TUI.CompactMode)
	require.NoError(t, os.WriteFile(config.GlobalConfigData(), []byte(`{"options":{"tui":{"compact_mode":true}}}`), 0o600))

	report := w.ReloadConfigAndPlugins(t.Context())

	require.NoError(t, report.ConfigErr)
	require.NoError(t, report.PluginsErr)
	require.True(t, w.Config().Options.TUI.CompactMode)

	require.NoError(t, os.WriteFile(filepath.Join(h.f.Config.WorkingDir(), "anvil.json"), []byte("{"), 0o600))
	require.Error(t, w.ReloadConfigAndPlugins(t.Context()).ConfigErr)
}

func TestAttachedPermissionLastTriage(t *testing.T) {
	h := start(t, false)
	at := time.Unix(1_800_000_000, 0)
	require.NoError(t, h.f.Config.SetLastPermissionTriage(at))
	w := attach(t, h)

	require.Equal(t, at, w.PermissionLastTriage())
}

func TestAttachedDroppedConfigWritersFail(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)

	require.ErrorIs(t, w.RemoveConfigField(config.ScopeGlobal, "options.debug"), remote.ErrDropped)
	require.ErrorIs(t, w.RefreshOAuthToken(t.Context(), config.ScopeGlobal, "anthropic"), remote.ErrDropped)
}

func TestConfigSetRecentModelsKeepsTheFirstMatchingModelsOptions(t *testing.T) {
	h := start(t, false)
	h.f.Config.Config().RecentModels = map[config.SelectedModelType][]config.SelectedModel{
		config.SelectedModelTypeLarge: {
			{Provider: "anthropic", Model: "other", ProviderOptions: map[string]any{"budget": "other"}},
			{Provider: "anthropic", Model: "claude-local", ProviderOptions: map[string]any{"budget": "first"}},
			{Provider: "anthropic", Model: "claude-local", ProviderOptions: map[string]any{"budget": "second"}},
		},
	}

	_, err := h.client("tui").Call(t.Context(), "config.set", map[string]any{
		"scope": "global", "key": "recent_models.large", "value": []api.SelectedModel{{Provider: "anthropic", Model: "claude-local"}},
	}, nil)
	require.NoError(t, err)

	got := h.f.Config.Config().RecentModels[config.SelectedModelTypeLarge]
	require.Equal(t, []config.SelectedModel{{Provider: "anthropic", Model: "claude-local", ProviderOptions: map[string]any{"budget": "first"}}}, got)
}

func TestOnlyAWriteThatChangesTheModelRebuildsTheAgent(t *testing.T) {
	h := start(t, false)
	before := h.f.Workspace.AgentModel().ModelCfg

	var res api.ConfigWriteResult
	_, err := h.client("tui").Call(t.Context(), "config.set", map[string]any{"scope": "global", "key": "options.disable_notifications", "value": true}, &res)
	require.NoError(t, err)

	require.True(t, res.Config.Options.DisableNotifications)
	require.NotEqual(t, before.Model, h.f.Config.Config().Models[config.SelectedModelTypeLarge].Model, "the write reloaded config from disk, which names another model")
	require.Equal(t, before, h.f.Workspace.AgentModel().ModelCfg, "a setting that doesn't touch the model doesn't rebuild the agent")
}

func TestProviderTestWithoutAKeyQuotesItsErrorAsIs(t *testing.T) {
	h := start(t, false)
	h.f.Config.Config().Providers.Set("gtest", config.ProviderConfig{ID: "gtest", Type: catwalk.TypeGoogle, BaseURL: "http://127.0.0.1:1"})

	var res api.ProviderTestResult
	_, err := h.client("tui").Call(t.Context(), "provider.test", map[string]any{"provider": "gtest"}, &res)
	require.NoError(t, err)

	require.False(t, res.OK)
	require.NotEmpty(t, res.Error)
	require.NotContains(t, res.Error, "[key]")
}

func TestProviderTestTriesTheFirstKnownProvider(t *testing.T) {
	h := start(t, false)
	known := h.f.Config.KnownProviders()
	require.NotEmpty(t, known)
	h.f.Config.Config().Providers.Del(string(known[0].ID))

	var res api.ProviderTestResult
	_, err := h.client("tui").Call(t.Context(), "provider.test", map[string]any{"provider": string(known[0].ID), "api_key": "k"}, &res)

	require.NoError(t, err)
}

func TestAModelChosenInTheServingWindowReachesClients(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("gui"), []string{api.ScopeProject}, "")
	large := h.f.Config.Config().Models[config.SelectedModelTypeLarge]
	large.ReasoningEffort = "high"

	require.NoError(t, h.f.Config.UpdatePreferredModel(config.ScopeGlobal, config.SelectedModelTypeLarge, large))

	until(t, events, func(ev api.Event) bool {
		if ev.Type != api.EventConfigChanged {
			return false
		}
		var c api.Config
		require.NoError(t, json.Unmarshal(ev.Data, &c))
		return c.Models[string(config.SelectedModelTypeLarge)].ReasoningEffort == "high"
	})
}

func TestProviderTestRunsTheKeyCommandOnce(t *testing.T) {
	h := start(t, false)
	runs := filepath.ToSlash(filepath.Join(t.TempDir(), "runs"))
	key := fmt.Sprintf("$(echo x >> %q; echo k)", runs)
	h.f.Config.Config().Providers.Set("gtest", config.ProviderConfig{ID: "gtest", Type: catwalk.TypeGoogle, BaseURL: "http://127.0.0.1:1", APIKey: key})

	var res api.ProviderTestResult
	_, err := h.client("tui").Call(t.Context(), "provider.test", map[string]any{"provider": "gtest"}, &res)
	require.NoError(t, err)

	require.False(t, res.OK)
	got, err := os.ReadFile(runs)
	require.NoError(t, err)
	require.Equal(t, "x\n", string(got), "a key command such as a password manager's runs once per test")
}

// A config write's cursor covers the config.changed it caused, so a client
// that waits for the cursor has the new config.
func TestAConfigWritesCursorCoversItsConfigChanged(t *testing.T) {
	tests := map[string]struct {
		write   func(t *testing.T, c *apiclient.Client) string
		changed func(api.Config) bool
	}{
		"config.set": {
			write: func(t *testing.T, c *apiclient.Client) string {
				cursor, err := c.Call(t.Context(), "config.set", map[string]any{"scope": "global", "key": "options.tui.mouse", "value": false}, nil)
				require.NoError(t, err)
				return cursor
			},
			changed: func(c api.Config) bool { return c.Options.TUI.Mouse != nil && !*c.Options.TUI.Mouse },
		},
		"config.reload": {
			write: func(t *testing.T, c *apiclient.Client) string {
				require.NoError(t, os.WriteFile(config.GlobalConfigData(), []byte(`{"options":{"tui":{"compact_mode":true}}}`), 0o600))
				cursor, err := c.Call(t.Context(), "config.reload", nil, nil)
				require.NoError(t, err)
				return cursor
			},
			changed: func(c api.Config) bool { return c.Options.TUI.CompactMode },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := start(t, false)
			c := h.client("tui")
			events := stream(t, c, []string{api.ScopeProject}, "")
			until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })

			cursor := tc.write(t, c)

			got := until(t, events, func(ev api.Event) bool { return seqOf(t, ev.Seq) >= seqOf(t, cursor) })
			seen := false
			for _, ev := range got {
				if ev.Type != api.EventConfigChanged {
					continue
				}
				var published api.Config
				require.NoError(t, json.Unmarshal(ev.Data, &published))
				seen = seen || tc.changed(published)
			}
			require.True(t, seen, "the write's cursor covers the config it changed")
		})
	}
}

func TestProviderTestReportsAKeyThatWontResolveWithoutTestingIt(t *testing.T) {
	h := start(t, false)
	runs := filepath.ToSlash(filepath.Join(t.TempDir(), "runs"))
	key := fmt.Sprintf("$(echo x >> %q; exit 3)", runs)
	h.f.Config.Config().Providers.Set("gtest", config.ProviderConfig{ID: "gtest", Type: catwalk.TypeGoogle, BaseURL: "http://127.0.0.1:1", APIKey: key})

	var res api.ProviderTestResult
	_, err := h.client("tui").Call(t.Context(), "provider.test", map[string]any{"provider": "gtest"}, &res)
	require.NoError(t, err)

	require.False(t, res.OK)
	require.Contains(t, res.Error, "resolve the API key")
	got, err := os.ReadFile(runs)
	require.NoError(t, err)
	require.Equal(t, "x\n", string(got), "a failing key command isn't run again by the connection test")
}
