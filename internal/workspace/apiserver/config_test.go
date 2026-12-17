package apiserver_test

import (
	"encoding/json"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/stretchr/testify/require"
)

// fixtureSecrets fills every credential the config holds with a value the
// tests can look for on the wire, and returns those values.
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
	require.Empty(t, w.NotCarried())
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
	methods := []string{"config.set", "model.set_preferred", "provider.has_key"}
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
	require.NoError(t, w.SetConfigField(config.ScopeGlobal, "options.disable_notifications", true))
	require.NoError(t, w.SetConfigField(config.ScopeGlobal, "recent_models.large", recent))

	for _, cfg := range []*config.Config{w.Config(), h.f.Config.Config()} {
		require.True(t, cfg.Options.TUI.CompactMode)
		require.True(t, *cfg.Options.TUI.Transparent)
		require.True(t, cfg.Options.DisableNotifications)
		require.Equal(t, recent, cfg.RecentModels[config.SelectedModelTypeLarge])
	}
	requireReason(t, w.SetConfigField(config.ScopeGlobal, "options.debug", true), api.ReasonForbidden)
	require.Empty(t, w.NotCarried())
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
	require.Empty(t, w.NotCarried())
}
