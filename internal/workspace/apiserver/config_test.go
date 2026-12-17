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
