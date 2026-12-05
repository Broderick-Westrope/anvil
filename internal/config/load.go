package config

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/discover"
	"github.com/Broderick-Westrope/anvil/internal/env"
	"github.com/Broderick-Westrope/anvil/internal/filepathext"
	"github.com/Broderick-Westrope/anvil/internal/fsext"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	anthropicoauth "github.com/Broderick-Westrope/anvil/internal/oauth/anthropic"
	powernapConfig "github.com/charmbracelet/x/powernap/pkg/config"
	"github.com/qjebbs/go-jsons"
)

const defaultCatwalkURL = "https://catwalk.charm.land"

// Load loads the configuration from the default paths and returns a
// ConfigStore that owns both the pure-data Config and all runtime state.
func Load(workingDir, dataDir string, debug bool) (*ConfigStore, error) {
	// Freeze the trusted user-level paths and the bouncer API key before
	// anything below can apply config-provided env.
	trustedPaths := trustedConfigPaths()
	trustedBouncer, err := loadTrustedBouncer(trustedPaths)
	if err != nil {
		return nil, err
	}
	trustedUser, err := loadUserSettings(trustedPaths)
	if err != nil {
		return nil, err
	}

	configPaths := lookupConfigs(workingDir)

	cfg, loadedPaths, err := loadFromConfigPaths(configPaths)
	if err != nil {
		return nil, fmt.Errorf("failed to load config from paths %v: %w", configPaths, err)
	}
	rawProjectDir := rawProjectDirectory(cfg)

	cfg.setDefaults(workingDir, dataDir)

	store := &ConfigStore{
		config:           cfg,
		workingDir:       workingDir,
		globalConfigPath: GlobalConfig(),
		globalDataPath:   GlobalConfigData(),
		workspacePath:    filepath.Join(cfg.Options.ProjectDirectory, fmt.Sprintf("%s.json", appName)),
		loadedPaths:      loadedPaths,
		trustedPaths:     trustedPaths,
		trustedBouncer:   trustedBouncer,

		rawProjectDirectory: rawProjectDir,
	}

	if debug {
		cfg.Options.Debug = true
	}

	// Load workspace config last so it has highest priority.
	if wsData, err := os.ReadFile(store.workspacePath); err == nil && len(wsData) > 0 {
		if !json.Valid(wsData) {
			return nil, fmt.Errorf("invalid JSON in config file %s", store.workspacePath)
		}
		merged, mergeErr := loadFromBytes(append([][]byte{mustMarshalConfig(cfg)}, wsData))
		if mergeErr == nil {
			// Preserve defaults that setDefaults already applied.
			dataDir := cfg.Options.ProjectDirectory
			*cfg = *merged
			cfg.setDefaults(workingDir, dataDir)
			store.config = cfg
			store.loadedPaths = append(store.loadedPaths, store.workspacePath)
		}
	}

	cfg.applyTrustedBouncer(trustedBouncer)
	cfg.applyUserSettings(trustedUser)

	// Validate hooks after all config merging is complete so workspace
	// hooks also get their matcher regexes compiled.
	if err := cfg.ValidateHooks(); err != nil {
		return nil, fmt.Errorf("invalid hook configuration: %w", err)
	}

	if err := cfg.ValidateMCPAuth(); err != nil {
		return nil, fmt.Errorf("invalid MCP auth configuration: %w", err)
	}
	if err := cfg.ValidateMCPRoutes(); err != nil {
		return nil, fmt.Errorf("invalid MCP route configuration: %w", err)
	}
	if err := cfg.Tools.WebSearch.Validate(); err != nil {
		return nil, fmt.Errorf("invalid tools.web_search configuration: %w", err)
	}

	store.insideWorktree = isInsideWorktree()
	cfg.applyLoadAdjustments(store.insideWorktree)

	// Load known providers, this loads the config from catwalk
	providers, err := Providers(cfg)
	if err != nil {
		return nil, err
	}
	store.knownProviders = providers

	env := env.New()
	// Configure providers
	valueResolver := NewShellVariableResolver(env)
	store.resolver = valueResolver

	// Hold writeMu during initial load to prevent configureProviders
	// from triggering auto-reload via RemoveConfigField.
	store.writeMu.Lock()
	defer store.writeMu.Unlock()

	// Apply top-level env vars before configuring providers so variables
	// like AWS_PROFILE are visible to the AWS SDK credential chain.
	cfg.applyEnv(valueResolver)

	if err := cfg.configureProviders(context.Background(), store, env, valueResolver, store.knownProviders); err != nil {
		return nil, fmt.Errorf("failed to configure providers: %w", err)
	}

	if !cfg.IsConfigured() {
		slog.Warn("No providers configured")
		store.captureStartupSnapshot()
		return store, nil
	}

	resolved, err := resolveSelectedModels(cfg, store.knownProviders)
	if err != nil {
		return nil, fmt.Errorf("failed to configure selected models: %w", err)
	}
	cfg.Models[SelectedModelTypeLarge] = resolved.Large
	cfg.Models[SelectedModelTypeSmall] = resolved.Small

	// Persist any fallback corrections while we still hold writeMu.
	if resolved.LargeFallback {
		if err := store.updateLocked(ScopeGlobal, func(c *Config) map[string]any {
			return store.updatePreferredModelFields(c, SelectedModelTypeLarge, resolved.Large)
		}); err != nil {
			return nil, fmt.Errorf("failed to update preferred large model: %w", err)
		}
	}
	if resolved.SmallFallback {
		if err := store.updateLocked(ScopeGlobal, func(c *Config) map[string]any {
			return store.updatePreferredModelFields(c, SelectedModelTypeSmall, resolved.Small)
		}); err != nil {
			return nil, fmt.Errorf("failed to update preferred small model: %w", err)
		}
	}
	store.SetupAgents()

	// Capture initial staleness snapshot
	store.captureStalenessSnapshot(loadedPaths)

	store.captureStartupSnapshot()
	return store, nil
}

// mustMarshalConfig marshals the config to JSON bytes, returning empty JSON on
// error.
func mustMarshalConfig(cfg *Config) []byte {
	data, err := json.Marshal(cfg)
	if err != nil {
		return []byte("{}")
	}
	return data
}

func PushPopAnvilEnv() func() {
	var found []string
	for _, ev := range os.Environ() {
		if strings.HasPrefix(ev, "ANVIL_") {
			pair := strings.SplitN(ev, "=", 2)
			if len(pair) != 2 {
				continue
			}
			found = append(found, strings.TrimPrefix(pair[0], "ANVIL_"))
		}
	}
	backups := make(map[string]string)
	for _, ev := range found {
		backups[ev] = os.Getenv(ev)
	}

	for _, ev := range found {
		os.Setenv(ev, os.Getenv("ANVIL_"+ev))
	}

	restore := func() {
		for k, v := range backups {
			os.Setenv(k, v)
		}
	}
	return restore
}

func (c *Config) configureProviders(ctx context.Context, store *ConfigStore, env env.Env, resolver VariableResolver, knownProviders []catwalk.Provider) error {
	knownProviderNames := make(map[string]bool)
	restore := PushPopAnvilEnv()
	defer restore()

	// When disable_default_providers is enabled, skip all default/embedded
	// providers entirely. Users must fully specify any providers they want.
	// We skip to the custom provider validation loop which handles all
	// user-configured providers uniformly.
	if c.Options.DisableDefaultProviders {
		knownProviders = nil
	}

	for _, p := range knownProviders {
		knownProviderNames[string(p.ID)] = true
		config, configExists := c.Providers.Get(string(p.ID))
		prepared, warnSkip, err := prepareKnownProvider(p, config, env, resolver)
		if err != nil {
			return err
		}
		if warnSkip != nil {
			if configExists {
				warnSkip()
				c.Providers.Del(string(p.ID))
			}
			continue
		}
		c.Providers.Set(string(p.ID), prepared)
	}

	discoveryResults := c.discoverCustomProviderModels(ctx, knownProviderNames, resolver)

	// Validate the custom providers.
	for id, providerConfig := range c.Providers.Seq2() {
		if knownProviderNames[id] {
			continue
		}
		prepared, ok, err := prepareCustomProvider(id, providerConfig, discoveryResults[id], resolver)
		if err != nil {
			return err
		}
		if !ok {
			c.Providers.Del(id)
			continue
		}
		c.Providers.Set(id, prepared)
	}

	if c.Providers.Len() == 0 && c.Options.DisableDefaultProviders {
		return fmt.Errorf("default providers are disabled and there are no custom providers are configured")
	}

	return nil
}

// prepareKnownProvider builds the config for a known provider. The user's
// config for it may override its endpoint, API key and models, and add
// headers. When the provider lacks the credentials its kind needs (see
// knownProviderCompletions), it returns a non-nil function that logs why;
// the caller calls it only when the user configured the provider.
func prepareKnownProvider(p catwalk.Provider, config ProviderConfig, env env.Env, resolver VariableResolver) (ProviderConfig, func(), error) {
	p.APIEndpoint = cmp.Or(config.BaseURL, p.APIEndpoint)
	p.APIKey = cmp.Or(config.APIKey, p.APIKey)
	// The user's models come first and win over the known provider's models
	// with the same ID.
	if len(config.Models) > 0 {
		models := []catwalk.Model{}
		seen := make(map[string]bool)
		for _, model := range slices.Concat(config.Models, p.Models) {
			if seen[model.ID] {
				continue
			}
			seen[model.ID] = true
			model.Name = cmp.Or(model.Name, model.ID)
			models = append(models, model)
		}
		p.Models = models
	}

	headers := map[string]string{}
	maps.Copy(headers, p.DefaultHeaders)
	maps.Copy(headers, config.ExtraHeaders)
	if err := resolveProviderHeaders(string(p.ID), headers, resolver); err != nil {
		return ProviderConfig{}, nil, err
	}
	prepared := ProviderConfig{
		ID:                 string(p.ID),
		Name:               p.Name,
		BaseURL:            p.APIEndpoint,
		APIKey:             p.APIKey,
		APIKeyTemplate:     p.APIKey, // Store original template for re-resolution
		AuthMode:           config.AuthMode,
		OAuthToken:         config.OAuthToken,
		Type:               p.Type,
		Disable:            config.Disable,
		SystemPromptPrefix: config.SystemPromptPrefix,
		ExtraHeaders:       headers,
		ExtraBody:          config.ExtraBody,
		ExtraParams:        make(map[string]string),
		Models:             p.Models,
		ChatGPTModels:      config.ChatGPTModels,
		GrokModels:         config.GrokModels,
	}

	complete, ok := knownProviderCompletions[p.ID]
	if !ok {
		complete = completeAPIKeyProvider
	}
	return prepared, complete(&prepared, env, resolver), nil
}

// providerCompletion completes prepared with the settings its kind of
// known provider needs, which may mean reading the environment or the
// keychain. When the provider lacks the credentials to be used, it returns
// a non-nil function that logs why at its own call site.
type providerCompletion func(prepared *ProviderConfig, env env.Env, resolver VariableResolver) func()

// knownProviderCompletions holds the completion for each known provider
// that needs more than an API key.
var knownProviderCompletions = map[catwalk.InferenceProvider]providerCompletion{
	catwalk.InferenceProviderAnthropic:     completeAnthropicProvider,
	catwalk.InferenceProviderVertexAI:      completeVertexAIProvider,
	catwalk.InferenceProviderAzure:         completeAzureProvider,
	catwalk.InferenceProviderBedrock:       completeBedrockProvider,
	catwalk.InferenceProviderBedrockEurope: completeBedrockProvider,
}

func completeAPIKeyProvider(prepared *ProviderConfig, _ env.Env, resolver VariableResolver) func() {
	// An OAuth login is a credential too: OpenAI signed in with ChatGPT, or
	// xAI with Grok, is configured without an API key.
	if prepared.OAuthToken == nil && !hasAPIKey(resolver, prepared.APIKey) {
		return func() {
			slog.Warn("Skipping provider due to missing API key", "provider", prepared.ID)
		}
	}
	return nil
}

func completeAnthropicProvider(prepared *ProviderConfig, _ env.Env, resolver VariableResolver) func() {
	configureAnthropicAuth(prepared, prepared.AuthMode)
	switch prepared.AuthMode {
	case AuthModeOAuth:
		if prepared.OAuthToken == nil {
			return func() {
				slog.Warn(
					"Skipping Anthropic provider — auth_mode is \"oauth\" "+
						"but no OAuth credentials found. Run `claude /login` "+
						"to authenticate.",
					"provider", prepared.ID,
				)
			}
		}
	case AuthModeAPIKey:
		if !hasAPIKey(resolver, prepared.APIKeyTemplate) {
			return func() {
				slog.Warn(
					"Skipping Anthropic provider — auth_mode is \"api-key\" "+
						"but no API key found. Set ANTHROPIC_API_KEY.",
					"provider", prepared.ID,
				)
			}
		}
	default:
		if prepared.OAuthToken == nil && !hasAPIKey(resolver, prepared.APIKeyTemplate) {
			return func() {
				slog.Warn(
					"Skipping Anthropic provider — no OAuth credentials or "+
						"API key found. Run `claude /login` to authenticate, "+
						"or set ANTHROPIC_API_KEY.",
					"provider", prepared.ID,
				)
			}
		}
	}
	return nil
}

func completeVertexAIProvider(prepared *ProviderConfig, env env.Env, _ VariableResolver) func() {
	var (
		project  = env.Get("VERTEXAI_PROJECT")
		location = env.Get("VERTEXAI_LOCATION")
	)
	if project == "" || location == "" {
		return func() {
			slog.Warn("Skipping Vertex AI provider due to missing credentials")
		}
	}
	prepared.ExtraParams["project"] = project
	prepared.ExtraParams["location"] = location
	return nil
}

func completeAzureProvider(prepared *ProviderConfig, env env.Env, resolver VariableResolver) func() {
	endpoint, err := resolver.ResolveValue(prepared.BaseURL)
	if err != nil || endpoint == "" {
		return func() {
			slog.Warn("Skipping Azure provider due to missing API endpoint", "provider", prepared.ID, "error", err)
		}
	}
	prepared.BaseURL = endpoint
	prepared.ExtraParams["apiVersion"] = env.Get("AZURE_OPENAI_API_VERSION")
	return nil
}

func completeBedrockProvider(prepared *ProviderConfig, env env.Env, _ VariableResolver) func() {
	if prepared.APIKey == "" && !hasAWSCredentials(env) {
		return func() {
			slog.Warn("Skipping Bedrock provider due to missing AWS credentials")
		}
	}
	return nil
}

// hasAPIKey reports whether key resolves to a non-empty value. A key that
// fails to resolve counts as missing.
func hasAPIKey(resolver VariableResolver, key string) bool {
	v, err := resolver.ResolveValue(key)
	return v != "" && err == nil
}

// resolveProviderHeaders resolves provider headers in place. Provider
// headers use the same error contract as MCP headers: a failing $(...)
// aborts the provider load with a clear message, and a header that
// resolves to the empty string (unset bare $VAR under lenient nounset,
// $(echo), or literal "") is dropped from the outgoing request.
func resolveProviderHeaders(id string, headers map[string]string, resolver VariableResolver) error {
	for k, v := range headers {
		resolved, err := resolver.ResolveValue(v)
		if err != nil {
			return fmt.Errorf("resolving provider %s header %q: %w", id, k, err)
		}
		if resolved == "" {
			delete(headers, k)
			continue
		}
		headers[k] = resolved
	}
	return nil
}

type discoveryResult struct {
	models []catwalk.Model
	err    error
}

// discoverCustomProviderModels discovers models concurrently for the
// custom providers that need it, keyed by provider ID. A provider needs
// discovery when discover_models is explicitly true, or when the models
// list is empty (auto-trigger, unless opted out).
func (c *Config) discoverCustomProviderModels(ctx context.Context, knownProviderNames map[string]bool, resolver VariableResolver) map[string]*discoveryResult {
	discoveryResults := make(map[string]*discoveryResult)
	var mu sync.Mutex
	var wg sync.WaitGroup

	discoverCtx, discoverCancel := context.WithTimeout(ctx, 3*time.Second)
	defer discoverCancel()
	for id, pc := range c.Providers.Seq2() {
		if knownProviderNames[id] {
			continue
		}
		if pc.Disable || pc.BaseURL == "" {
			continue
		}
		wantsDiscovery := pc.AutoDiscoverModels != nil && *pc.AutoDiscoverModels
		autoTrigger := len(pc.Models) == 0 && (pc.AutoDiscoverModels == nil || *pc.AutoDiscoverModels)
		if !wantsDiscovery && !autoTrigger {
			continue
		}
		providerID := cmp.Or(pc.ID, id)
		cfg := discover.Config{
			ID:             providerID,
			BaseURL:        pc.BaseURL,
			APIKey:         pc.APIKey,
			ExtraHeaders:   pc.ExtraHeaders,
			ExistingModels: pc.Models,
		}
		providerType := cmp.Or(pc.Type, catwalk.TypeOpenAICompat)
		wg.Go(func() {
			models, err := discover.DiscoverModels(discoverCtx, cfg, resolver)
			if err == nil && len(models) > 0 {
				if enricher := discover.GetEnricher(string(providerType)); enricher != nil {
					var enrichErr error
					models, enrichErr = enricher.EnrichModels(discoverCtx, cfg, resolver, models)
					if enrichErr != nil {
						slog.Debug("Model enrichment failed", "provider", id, "error", enrichErr)
					}
				}
			}
			mu.Lock()
			discoveryResults[id] = &discoveryResult{models: models, err: err}
			mu.Unlock()
		})
	}
	wg.Wait()
	return discoveryResults
}

// prepareCustomProvider validates a user-defined provider and fills in its
// defaults and any models discovery found for it (discovered is nil when
// discovery didn't run). It logs why and returns false when the provider
// can't be used.
func prepareCustomProvider(id string, providerConfig ProviderConfig, discovered *discoveryResult, resolver VariableResolver) (ProviderConfig, bool, error) {
	providerConfig.ID = id
	providerConfig.Name = cmp.Or(providerConfig.Name, id) // Use ID as name if not set
	providerConfig.Type = cmp.Or(providerConfig.Type, catwalk.TypeOpenAICompat)
	if !slices.Contains(catwalk.KnownProviderTypes(), providerConfig.Type) &&
		!discover.IsKnownCustomProvider(string(providerConfig.Type)) {
		slog.Warn("Skipping custom provider due to unsupported provider type", "provider", id)
		return providerConfig, false, nil
	}

	if providerConfig.Disable {
		slog.Debug("Skipping custom provider due to disable flag", "provider", id)
		return providerConfig, false, nil
	}
	if providerConfig.APIKey == "" {
		slog.Warn("Provider is missing API key, this might be OK for local providers", "provider", id)
	}
	if providerConfig.BaseURL == "" {
		slog.Warn("Skipping custom provider due to missing API endpoint", "provider", id)
		return providerConfig, false, nil
	}

	if discovered != nil {
		if discovered.err != nil {
			slog.Warn("Model discovery failed", "provider", id, "error", discovered.err)
			if len(providerConfig.Models) == 0 {
				slog.Warn("Skipping provider with no models after failed discovery", "provider", id)
				return providerConfig, false, nil
			}
		} else if len(discovered.models) > 0 {
			providerConfig.Models = discovered.models
			slog.Info("Discovered models for provider", "provider", id, "count", len(discovered.models))
		}
	}

	if len(providerConfig.Models) == 0 {
		slog.Warn("Skipping custom provider because the provider has no models", "provider", id)
		return providerConfig, false, nil
	}

	apiKey, err := resolver.ResolveValue(providerConfig.APIKey)
	if apiKey == "" || err != nil {
		slog.Warn("Provider is missing API key, this might be OK for local providers", "provider", id)
	}
	baseURL, err := resolver.ResolveValue(providerConfig.BaseURL)
	if baseURL == "" || err != nil {
		slog.Warn("Skipping custom provider due to missing API endpoint", "provider", id, "error", err)
		return providerConfig, false, nil
	}

	if err := resolveProviderHeaders(id, providerConfig.ExtraHeaders, resolver); err != nil {
		return providerConfig, false, err
	}
	return providerConfig, true, nil
}

// configureAnthropicAuth sets up Anthropic authentication on prepared based
// on the auth_mode setting:
//
//   - "api-key": skip OAuth entirely; require $ANTHROPIC_API_KEY.
//   - "oauth": require OAuth credentials (config or Claude CLI); fail if
//     none are found rather than falling back to API key.
//   - "" (auto): try OAuth first (subscription auth is free vs per-token
//     billing), fall back to API key.
func configureAnthropicAuth(prepared *ProviderConfig, mode AuthMode) {
	configureAnthropicAuthWith(prepared, mode, anthropicoauth.ReadCredentials)
}

// configureAnthropicAuthWith is the implementation of
// configureAnthropicAuth that accepts a credential reader for
// testability.
func configureAnthropicAuthWith(prepared *ProviderConfig, mode AuthMode, readCreds func() (*oauth.Token, error)) {
	if mode == AuthModeAPIKey {
		slog.Debug("Anthropic auth_mode is api-key, skipping OAuth")
		prepared.OAuthToken = nil
		return
	}

	// AuthModeOAuth and AuthModeAuto both try OAuth here. The difference
	// between them is enforced by completeAnthropicProvider: oauth skips
	// the provider when no credentials are found, while auto falls back to
	// the API key check.
	if prepared.OAuthToken != nil {
		prepared.SetupAnthropic()
		return
	}
	token, err := readCreds()
	if err != nil {
		slog.Warn("Failed to read Anthropic OAuth credentials", "error", err)
		return
	}
	if token != nil {
		slog.Info("Auto-detected Anthropic OAuth credentials from Claude CLI")
		prepared.OAuthToken = token
		prepared.SetupAnthropic()
	}
}

// applyEnv sets top-level env vars from the config. Keys are sorted for
// deterministic ordering so that vars referencing other vars via the
// value resolver produce consistent results.
func (c *Config) applyEnv(resolver VariableResolver) {
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		resolved, err := resolver.ResolveValue(c.Env[k])
		if err != nil {
			slog.Warn("Skipping env var due to resolution failure", "key", k, "value", c.Env[k], "error", err)
			continue
		}
		os.Setenv(k, resolved)
	}
}

func (c *Config) setDefaults(workingDir, dataDir string) {
	if c.Options == nil {
		c.Options = &Options{}
	}
	// Migrate deprecated data_directory to project_directory.
	if c.Options.ProjectDirectory == "" && c.Options.DeprecatedDataDirectory != "" {
		c.Options.ProjectDirectory = c.Options.DeprecatedDataDirectory
		c.Options.DeprecatedDataDirectory = ""
	}
	if c.Options.TUI == nil {
		c.Options.TUI = &TUIOptions{}
	}
	if dataDir != "" {
		c.Options.ProjectDirectory = dataDir
	} else if c.Options.ProjectDirectory == "" {
		if path, ok := fsext.LookupClosestBounded(workingDir, projectBoundary(workingDir), defaultProjectDirectory); ok {
			c.Options.ProjectDirectory = path
		} else {
			c.Options.ProjectDirectory = filepath.Join(workingDir, defaultProjectDirectory)
		}
	}
	c.Options.ProjectDirectory = filepath.Clean(filepathext.SmartJoin(workingDir, c.Options.ProjectDirectory))
	if c.Providers == nil {
		c.Providers = csync.NewMap[string, ProviderConfig]()
	}
	if c.Models == nil {
		c.Models = make(map[SelectedModelType]SelectedModel)
	}
	if c.RecentModels == nil {
		c.RecentModels = make(map[SelectedModelType][]SelectedModel)
	}
	if c.MCP == nil {
		c.MCP = make(map[string]MCPConfig)
	}
	if c.LSP == nil {
		c.LSP = make(map[string]LSPConfig)
	}

	// Apply defaults to LSP configurations
	c.applyLSPDefaults()

	// Add the default context paths if they are not already present
	c.Options.ContextPaths = append(slices.Clone(defaultContextPaths), c.Options.ContextPaths...)
	slices.Sort(c.Options.ContextPaths)
	c.Options.ContextPaths = slices.Compact(c.Options.ContextPaths)

	// Add the default skills directories if not already present.
	for _, dir := range GlobalSkillsDirs() {
		if !slices.Contains(c.Options.SkillsPaths, dir) {
			c.Options.SkillsPaths = append(c.Options.SkillsPaths, dir)
		}
	}

	// Project specific skills dirs.
	c.Options.SkillsPaths = append(c.Options.SkillsPaths, ProjectSkillsDir(workingDir)...)

	if str, ok := os.LookupEnv("ANVIL_DISABLE_PROVIDER_AUTO_UPDATE"); ok {
		c.Options.DisableProviderAutoUpdate, _ = strconv.ParseBool(str)
	}

	if str, ok := os.LookupEnv("ANVIL_DISABLE_DEFAULT_PROVIDERS"); ok {
		c.Options.DisableDefaultProviders, _ = strconv.ParseBool(str)
	}

	c.Options.InitializeAs = cmp.Or(c.Options.InitializeAs, defaultInitializeAs)
}

// powernapDefaults caches the powernap default LSP server catalog. The
// catalog is static and immutable for the life of the process, but
// building it (NewManager + LoadDefaults) is expensive and was previously
// repeated on every config reload. We load it once and only ever read from
// it via GetServer, so a shared instance is safe.
var (
	powernapDefaultsOnce sync.Once
	powernapDefaults     *powernapConfig.Manager
)

func lspDefaultsManager() *powernapConfig.Manager {
	powernapDefaultsOnce.Do(func() {
		m := powernapConfig.NewManager()
		// LoadDefaults only fails on malformed embedded defaults, which
		// would be a build-time bug; treat the manager as usable either
		// way so a transient error never wedges config loading.
		_ = m.LoadDefaults()
		powernapDefaults = m
	})
	return powernapDefaults
}

// applyLSPDefaults applies default values from powernap to LSP configurations.
func (c *Config) applyLSPDefaults() {
	// Reuse the process-wide default catalog; building it per reload was a
	// significant chunk of reload latency.
	configManager := lspDefaultsManager()

	// Apply defaults to each LSP configuration
	for name, cfg := range c.LSP {
		// Try to get defaults from powernap based on name or command name.
		base, ok := configManager.GetServer(name)
		if !ok {
			base, ok = configManager.GetServer(cfg.Command)
			if !ok {
				continue
			}
		}
		if cfg.Options == nil {
			cfg.Options = base.Settings
		}
		if cfg.InitOptions == nil {
			cfg.InitOptions = base.InitOptions
		}
		if len(cfg.FileTypes) == 0 {
			cfg.FileTypes = base.FileTypes
		}
		if len(cfg.RootMarkers) == 0 {
			cfg.RootMarkers = base.RootMarkers
		}
		cfg.Command = cmp.Or(cfg.Command, base.Command)
		if len(cfg.Args) == 0 {
			cfg.Args = base.Args
		}
		if len(cfg.Env) == 0 {
			cfg.Env = base.Environment
		}
		// Update the config in the map
		c.LSP[name] = cfg
	}
}

func (c *Config) defaultModelSelection(knownProviders []catwalk.Provider) (largeModel SelectedModel, smallModel SelectedModel, err error) {
	if len(knownProviders) == 0 && c.Providers.Len() == 0 {
		err = fmt.Errorf("no providers configured, please configure at least one provider")
		return largeModel, smallModel, err
	}

	// Use the first provider enabled based on the known providers order
	// if no provider found that is known use the first provider configured
	for _, p := range knownProviders {
		providerConfig, ok := c.Providers.Get(string(p.ID))
		if !ok || providerConfig.Disable {
			continue
		}
		defaultLargeModel := c.GetModel(string(p.ID), p.DefaultLargeModelID)
		if defaultLargeModel == nil {
			slog.Warn("Default large model %s not found for provider %s", p.DefaultLargeModelID, p.ID)
			if len(providerConfig.Models) == 0 {
				return largeModel, smallModel, fmt.Errorf("default large model %s not found for provider %s", p.DefaultLargeModelID, p.ID)
			}
			defaultLargeModel = &providerConfig.Models[0]
		}
		largeModel = SelectedModel{
			Provider:        string(p.ID),
			Model:           defaultLargeModel.ID,
			MaxTokens:       defaultLargeModel.DefaultMaxTokens,
			ReasoningEffort: defaultLargeModel.DefaultReasoningEffort,
		}

		defaultSmallModel := c.GetModel(string(p.ID), p.DefaultSmallModelID)
		if defaultSmallModel == nil {
			slog.Warn("Default small model %s not found for provider %s", p.DefaultSmallModelID, p.ID)
			if len(providerConfig.Models) == 0 {
				return largeModel, smallModel, fmt.Errorf("default small model %s not found for provider %s", p.DefaultSmallModelID, p.ID)
			}
			defaultSmallModel = &providerConfig.Models[0]
		}
		smallModel = SelectedModel{
			Provider:        string(p.ID),
			Model:           defaultSmallModel.ID,
			MaxTokens:       defaultSmallModel.DefaultMaxTokens,
			ReasoningEffort: defaultSmallModel.DefaultReasoningEffort,
		}
		return largeModel, smallModel, err
	}

	enabledProviders := c.EnabledProviders()
	slices.SortFunc(enabledProviders, func(a, b ProviderConfig) int {
		return strings.Compare(a.ID, b.ID)
	})

	if len(enabledProviders) == 0 {
		err = fmt.Errorf("no providers configured, please configure at least one provider")
		return largeModel, smallModel, err
	}

	providerConfig := enabledProviders[0]
	if len(providerConfig.Models) == 0 {
		err = fmt.Errorf("provider %s has no models configured", providerConfig.ID)
		return largeModel, smallModel, err
	}
	defaultLargeModel := c.GetModel(providerConfig.ID, providerConfig.Models[0].ID)
	largeModel = SelectedModel{
		Provider:  providerConfig.ID,
		Model:     defaultLargeModel.ID,
		MaxTokens: defaultLargeModel.DefaultMaxTokens,
	}
	defaultSmallModel := c.GetModel(providerConfig.ID, providerConfig.Models[0].ID)
	smallModel = SelectedModel{
		Provider:  providerConfig.ID,
		Model:     defaultSmallModel.ID,
		MaxTokens: defaultSmallModel.DefaultMaxTokens,
	}
	return largeModel, smallModel, err
}

// resolvedModels holds the result of resolving user-configured model
// selections against the provider catalog.
type resolvedModels struct {
	Large         SelectedModel
	Small         SelectedModel
	LargeFallback bool // true if Large was corrected to a default
	SmallFallback bool // true if Small was corrected to a default
}

// resolveSelectedModels validates the user's configured model selections
// against the provider catalog, falling back to defaults when a model ID is
// invalid. It is pure resolution logic: it does not mutate the store or
// touch disk. The caller assigns the results to c.Models and persists any
// fallback corrections as appropriate.
func resolveSelectedModels(cfg *Config, knownProviders []catwalk.Provider) (resolvedModels, error) {
	var result resolvedModels
	defaultLarge, defaultSmall, err := cfg.defaultModelSelection(knownProviders)
	if err != nil {
		return result, fmt.Errorf("failed to select default models: %w", err)
	}
	large, small := defaultLarge, defaultSmall

	largeModelSelected, largeModelConfigured := cfg.Models[SelectedModelTypeLarge]
	if largeModelConfigured {
		large, result.LargeFallback = resolveSelectedModel(cfg, defaultLarge, largeModelSelected)
	}
	smallModelSelected, smallModelConfigured := cfg.Models[SelectedModelTypeSmall]
	if smallModelConfigured {
		small, result.SmallFallback = resolveSelectedModel(cfg, defaultSmall, smallModelSelected)
	}

	// When small isn't explicitly configured and the provider isn't a
	// known built-in, use the large model as the small model. This
	// prevents two different models from being requested concurrently
	// for local/openai-compat providers.
	if !smallModelConfigured {
		isKnownProvider := slices.ContainsFunc(knownProviders, func(kp catwalk.Provider) bool {
			return string(kp.ID) == small.Provider
		})
		if !isKnownProvider {
			slog.Warn("Using large model as small model for unknown provider", "provider", large.Provider, "model", large.Model)
			small = large
		}
	}

	result.Large = large
	result.Small = small
	return result, nil
}

// resolveSelectedModel lays a configured model selection over the default
// one for its type, taking any setting the selection leaves unset from the
// default or the model. It returns the default and fallback true when the
// selected model isn't one of its provider's models.
func resolveSelectedModel(cfg *Config, def, selected SelectedModel) (SelectedModel, bool) {
	resolved := def
	resolved.Model = cmp.Or(selected.Model, resolved.Model)
	resolved.Provider = cmp.Or(selected.Provider, resolved.Provider)
	model := cfg.GetModel(resolved.Provider, resolved.Model)
	if model == nil {
		return def, true
	}
	resolved.MaxTokens = model.DefaultMaxTokens
	if selected.MaxTokens > 0 {
		resolved.MaxTokens = selected.MaxTokens
	}
	resolved.ReasoningEffort = cmp.Or(selected.ReasoningEffort, model.DefaultReasoningEffort)
	resolved.Think = selected.Think
	resolved.Temperature = cmp.Or(selected.Temperature, resolved.Temperature)
	resolved.TopP = cmp.Or(selected.TopP, resolved.TopP)
	resolved.TopK = cmp.Or(selected.TopK, resolved.TopK)
	resolved.FrequencyPenalty = cmp.Or(selected.FrequencyPenalty, resolved.FrequencyPenalty)
	resolved.PresencePenalty = cmp.Or(selected.PresencePenalty, resolved.PresencePenalty)
	return resolved, false
}

// lookupConfigs searches config files starting at cwd and walking up
// through the current project. The upward walk stops at the git
// working tree root when one can be detected, otherwise at cwd itself,
// so an unrelated anvil.json placed above the project is never picked
// up. Global user-level config locations are always included
// regardless of the boundary.
//
// Later paths win when merged. The runtime data file comes before the
// user-maintained config so that anything the user wrote by hand
// outranks state Anvil persisted on its own (a model picked in the UI,
// a fallback written at startup, a copied MCP entry).
func lookupConfigs(cwd string) []string {
	// prepend default config paths
	configPaths := []string{
		systemConfigPath,
		GlobalConfigData(),
		GlobalConfig(),
	}

	configNames := []string{appName + ".json", "." + appName + ".json"}

	foundConfigs, err := fsext.LookupBounded(cwd, projectBoundary(cwd), configNames...)
	if err != nil {
		// returns at least default configs
		return configPaths
	}

	// reverse order so last config has more priority
	slices.Reverse(foundConfigs)

	return append(configPaths, foundConfigs...)
}

func loadFromConfigPaths(configPaths []string) (*Config, []string, error) {
	var configs [][]byte
	var loaded []string

	for _, path := range configPaths {
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, nil, fmt.Errorf("failed to open config file %s: %w", path, err)
		}
		if len(data) == 0 {
			continue
		}
		if !json.Valid(data) {
			return nil, nil, fmt.Errorf("invalid JSON in config file %s", path)
		}
		configs = append(configs, data)
		loaded = append(loaded, path)
	}

	cfg, err := loadFromBytes(configs)
	if err != nil {
		return nil, nil, err
	}

	// This validates all agent filters. It iterates over the agents in cfg and validates their
	// tools, skills, and mcps filter lists. It returns an error that identifies
	// the agent name and field if any list is invalid.
	for name, agent := range cfg.Agents {
		if err := ValidateFilterList(agent.AllowedTools); err != nil {
			return nil, nil, fmt.Errorf("agent %q tools: %w", name, err)
		}
		if err := ValidateFilterList(agent.AllowedSkills); err != nil {
			return nil, nil, fmt.Errorf("agent %q skills: %w", name, err)
		}
	}

	return cfg, loaded, nil
}

func loadFromBytes(configs [][]byte) (*Config, error) {
	if len(configs) == 0 {
		return &Config{}, nil
	}

	data, err := jsons.Merge(configs)
	if err != nil {
		return nil, err
	}
	var config Config
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	return &config, nil
}

func hasAWSCredentials(env env.Env) bool {
	if env.Get("AWS_BEARER_TOKEN_BEDROCK") != "" {
		return true
	}

	if env.Get("AWS_ACCESS_KEY_ID") != "" && env.Get("AWS_SECRET_ACCESS_KEY") != "" {
		return true
	}

	if env.Get("AWS_PROFILE") != "" || env.Get("AWS_DEFAULT_PROFILE") != "" {
		return true
	}

	if env.Get("AWS_REGION") != "" || env.Get("AWS_DEFAULT_REGION") != "" {
		return true
	}

	if env.Get("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") != "" ||
		env.Get("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "" {
		return true
	}

	// File-based credential discovery requires filesystem stats, so do it
	// last and skip it under test. Checking testing.Testing() before the
	// os.Stat call (rather than after, in the && tail) ensures the syscall
	// is never issued during tests, where it otherwise ran unconditionally
	// and only had its result discarded.
	if testing.Testing() {
		return false
	}
	if _, err := os.Stat(filepath.Join(home.Dir(), ".aws/credentials")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(home.Dir(), ".aws/login")); err == nil {
		return true
	}

	return false
}

// GlobalConfig returns the global configuration file path for the application.
func GlobalConfig() string {
	if anvilGlobal := os.Getenv("ANVIL_GLOBAL_CONFIG"); anvilGlobal != "" {
		return filepath.Join(anvilGlobal, fmt.Sprintf("%s.json", appName))
	}
	return filepath.Join(home.Config(), appName, fmt.Sprintf("%s.json", appName))
}

// GlobalCacheDir returns the path to the global cache directory for the
// application.
func GlobalCacheDir() string {
	if anvilCache := os.Getenv("ANVIL_CACHE_DIR"); anvilCache != "" {
		return anvilCache
	}
	if xdgCacheHome := os.Getenv("XDG_CACHE_HOME"); xdgCacheHome != "" {
		return filepath.Join(xdgCacheHome, appName)
	}
	if runtime.GOOS == "windows" {
		localAppData := cmp.Or(
			os.Getenv("LOCALAPPDATA"),
			filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local"),
		)
		return filepath.Join(localAppData, appName, "cache")
	}
	return filepath.Join(home.Dir(), ".cache", appName)
}

// ProjectConfigs returns list of current project configs paths.
func ProjectConfigs(cwd string) []string {
	return lookupConfigs(cwd)
}

// GlobalConfigData returns the path to the main data directory for the application.
// this config is used when the app overrides configurations instead of updating the global config.
func GlobalConfigData() string {
	if anvilData := os.Getenv("ANVIL_GLOBAL_DATA"); anvilData != "" {
		return filepath.Join(anvilData, fmt.Sprintf("%s.json", appName))
	}
	if xdgDataHome := os.Getenv("XDG_DATA_HOME"); xdgDataHome != "" {
		return filepath.Join(xdgDataHome, appName, fmt.Sprintf("%s.json", appName))
	}

	// return the path to the main data directory
	// for windows, it should be in `%LOCALAPPDATA%/anvil/`
	// for linux and macOS, it should be in `$HOME/.local/share/anvil/`
	if runtime.GOOS == "windows" {
		localAppData := cmp.Or(
			os.Getenv("LOCALAPPDATA"),
			filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local"),
		)
		return filepath.Join(localAppData, appName, fmt.Sprintf("%s.json", appName))
	}

	return filepath.Join(home.Dir(), ".local", "share", appName, fmt.Sprintf("%s.json", appName))
}

// GlobalDataDir returns the directory where global application data
// (e.g. the global database) is stored. It is the parent directory
// of the path returned by [GlobalConfigData].
func GlobalDataDir() string {
	return filepath.Dir(GlobalConfigData())
}

// GlobalWorkspaceDir returns the path to the global server workspace
// directory. This directory acts as a meta-workspace for the server
// process, giving it a real workingDir so that config loading, scoped
// writes, and provider resolution behave identically to project
// workspaces.
func GlobalWorkspaceDir() string {
	return GlobalDataDir()
}

func assignIfNil[T any](ptr **T, val T) {
	if *ptr == nil {
		*ptr = &val
	}
}

func isInsideWorktree() bool {
	bts, err := exec.CommandContext(
		context.Background(),
		"git", "rev-parse",
		"--is-inside-work-tree",
	).CombinedOutput()
	return err == nil && strings.TrimSpace(string(bts)) == "true"
}

// worktreeRoot returns the absolute path of the git working tree root for
// dir, or the empty string if dir is not inside a working tree (bare
// repositories, missing git binary, plain directories, or any other
// failure mode). Linked worktrees and submodules each report their own
// top-level, which is what callers want when bounding lookups.
// worktreeRootCache memoizes the git worktree root per directory. The root
// is stable for the life of the process, so we avoid re-shelling out to
// "git rev-parse" on every config reload. Keyed by the requested dir; the
// value is the resolved root ("" when dir is not in a git worktree).
var worktreeRootCache sync.Map // map[string]string

func worktreeRoot(dir string) string {
	if cached, ok := worktreeRootCache.Load(dir); ok {
		return cached.(string)
	}
	root := computeWorktreeRoot(dir)
	worktreeRootCache.Store(dir, root)
	return root
}

func computeWorktreeRoot(dir string) string {
	cmd := exec.CommandContext(
		context.Background(),
		"git", "rev-parse", "--show-toplevel",
	)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return ""
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	return abs
}

// projectBoundary returns the directory at which an upward configuration
// search rooted at dir should stop. It is the git working tree root when
// one can be detected, otherwise dir itself. Returning dir as a
// fallback keeps Anvil from silently adopting state files placed above
// the current project.
func projectBoundary(dir string) string {
	if root := worktreeRoot(dir); root != "" {
		return root
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}

// GlobalSkillsDirs returns the default directories for Agent Skills.
// Skills in these directories are auto-discovered and their files can be read
// without permission prompts.
func GlobalSkillsDirs() []string {
	if anvilSkills := os.Getenv("ANVIL_SKILLS_DIR"); anvilSkills != "" {
		return []string{anvilSkills}
	}

	paths := []string{
		filepath.Join(home.Config(), appName, "skills"),
		filepath.Join(home.Config(), "agents", "skills"),
		// Per the Agent Skills spec, scan ~/.agents/skills
		filepath.Join(home.Dir(), ".agents", "skills"),
		filepath.Join(home.Dir(), ".claude", "skills"),
	}

	// On Windows, also load from app data on top of `$HOME/.config/anvil`.
	// This is here mostly for backwards compatibility.
	if runtime.GOOS == "windows" {
		appData := cmp.Or(
			os.Getenv("LOCALAPPDATA"),
			filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local"),
		)
		paths = append(
			paths,
			filepath.Join(appData, appName, "skills"),
			filepath.Join(appData, "agents", "skills"),
		)
	}

	return paths
}

// projectSkillSubdirs lists the conventional subdirectories where
// project-level skills are discovered. Shared across working-dir and
// git-root lookups to prevent drift when a new convention is added.
var projectSkillSubdirs = []string{
	".agents/skills",
	".anvil/skills",
	".claude/skills",
	".cursor/skills",
}

// ProjectSkillsDir returns the default project directories for which Anvil
// will look for skills. In addition to the working directory, it also
// checks the git working tree root so that monorepo-level skills are
// discovered when the user is inside a subdirectory.
// Working-directory paths come first so local skills take precedence
// over monorepo-level ones.
func ProjectSkillsDir(workingDir string) []string {
	dirs := make([]string, 0, len(projectSkillSubdirs)*2)
	for _, sub := range projectSkillSubdirs {
		dirs = append(dirs, filepath.Join(workingDir, sub))
	}

	// When the working directory is inside a git repository, also look at
	// the repository root so monorepo-level .agents/skills are found.
	if root := worktreeRoot(workingDir); root != "" && root != workingDir {
		for _, sub := range projectSkillSubdirs {
			dirs = append(dirs, filepath.Join(root, sub))
		}
	}

	return dirs
}

// applyLoadAdjustments migrates deprecated settings and fills the defaults
// that depend on the environment. Load and reloads both run it after
// merging, so a reload neither drops a migrated rule nor reports a spurious
// difference from startup.
func (c *Config) applyLoadAdjustments(insideWorktree bool) {
	if c.Permissions != nil && len(c.Permissions.AllowedTools) > 0 {
		slog.Warn("Deprecated 'permissions.allowed_tools' found, migrating to permission rules; update your anvil.json to use the new format",
			"allowed_tools", c.Permissions.AllowedTools,
		)
		c.Permissions.Rules = MigrateAllowedTools(c.Permissions.AllowedTools)
	}

	if !insideWorktree {
		const depth = 2
		const items = 100
		slog.Warn("No git repository detected in working directory, will limit file walk operations", "depth", depth, "items", items)
		assignIfNil(&c.Tools.Ls.MaxDepth, depth)
		assignIfNil(&c.Tools.Ls.MaxItems, items)
		assignIfNil(&c.Options.TUI.Completions.MaxDepth, depth)
		assignIfNil(&c.Options.TUI.Completions.MaxItems, items)
	}

	if isAppleTerminal() {
		slog.Warn("Detected Apple Terminal, enabling transparent mode")
		assignIfNil(&c.Options.TUI.Transparent, true)
	}
}

func isAppleTerminal() bool { return os.Getenv("TERM_PROGRAM") == "Apple_Terminal" }

// normalizeHookEvent maps user-provided event names to their canonical
// form. Matching is case-insensitive and accepts snake_case variants
// (e.g. "pre_tool_use" → "PreToolUse").
func normalizeHookEvent(name string) string {
	switch strings.ToLower(strings.ReplaceAll(name, "_", "")) {
	case "pretooluse":
		return "PreToolUse"
	default:
		return name
	}
}

// ValidateHooks normalizes event names and checks that every configured
// hook has a command and a syntactically valid matcher regex. Matcher
// compilation used for matching is owned by hooks.Runner; this function
// only validates up front so the user sees config errors at load time
// rather than on the first tool call.
func (c *Config) ValidateHooks() error {
	// Normalize event name keys.
	for event, eventHooks := range c.Hooks {
		canonical := normalizeHookEvent(event)
		if canonical != event {
			c.Hooks[canonical] = append(c.Hooks[canonical], eventHooks...)
			delete(c.Hooks, event)
		}
	}

	for event, eventHooks := range c.Hooks {
		for i, h := range eventHooks {
			if h.Command == "" {
				return fmt.Errorf("hook %s[%d]: command is required", event, i)
			}
			if h.Matcher == "" {
				continue
			}
			if _, err := regexp.Compile(h.Matcher); err != nil {
				return fmt.Errorf("hook %s[%d]: invalid matcher regex %q: %w", event, i, h.Matcher, err)
			}
		}
	}
	return nil
}

// Validate rejects a provider Anvil doesn't know, and a search API
// configured without its key. An empty provider means DuckDuckGo.
func (w ToolWebSearch) Validate() error {
	switch w.Provider {
	case "", WebSearchDuckDuckGo:
		return nil
	case WebSearchBrave, WebSearchTavily:
		if w.APIKey == "" {
			return fmt.Errorf("provider %q needs api_key", w.Provider)
		}
		return nil
	default:
		return fmt.Errorf("unknown provider %q (want duckduckgo, brave or tavily)", w.Provider)
	}
}

// ValidateMCPRoutes rejects an MCP server whose route isn't one Anvil
// knows, and a lazy server routed direct: a lazy server isn't connected
// when the tool list is fixed at startup, so it has nothing to list. An
// empty route means auto.
func (c *Config) ValidateMCPRoutes() error {
	for _, name := range slices.Sorted(maps.Keys(c.MCP)) {
		server := c.MCP[name]
		switch server.Route {
		case "", MCPRouteAuto, MCPRouteCatalogue:
		case MCPRouteDirect:
			if server.IsLazy() {
				return fmt.Errorf("mcp %q: lazy_description and route \"direct\" can't be combined; "+
					"remove route to reach it through the catalogue, or remove lazy_description "+
					"to connect it at startup and list it directly", name)
			}
		default:
			return fmt.Errorf("mcp %q: unknown route %q (want auto, catalogue or direct)", name, server.Route)
		}
	}
	return nil
}

// ValidateMCPAuth checks that every MCP server's auth configuration is
// consistent: unknown auth types are rejected, OAuth is only allowed on
// HTTP/SSE transports, and OAuth fields don't coexist with an explicit
// Authorization header.
func (c *Config) ValidateMCPAuth() error {
	for name, m := range c.MCP {
		switch m.Auth {
		case MCPAuthNone:
			// No auth — but OAuth-specific fields without auth are an
			// error so the user doesn't accidentally misconfigure.
			if m.ClientID != "" || m.ClientSecret != "" {
				return fmt.Errorf("mcp %q: clientId/clientSecret require auth: \"oauth\"", name)
			}

		case MCPAuthOAuth:
			// OAuth is only valid for HTTP/SSE transports.
			if m.Type == MCPStdio {
				return fmt.Errorf("mcp %q: auth \"oauth\" is not supported for stdio servers", name)
			}

			if m.URL == "" {
				return fmt.Errorf("mcp %q: auth \"oauth\" requires a non-empty url", name)
			}

			// Reject an explicit Authorization header alongside OAuth
			// — they would conflict at runtime.
			for k := range m.Headers {
				if strings.EqualFold(k, "Authorization") {
					return fmt.Errorf(
						"mcp %q: auth \"oauth\" cannot be combined with an Authorization header", name,
					)
				}
			}

		default:
			return fmt.Errorf("mcp %q: unknown auth type %q", name, m.Auth)
		}
	}
	return nil
}
