package apiconv

import (
	"slices"
	"strings"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
)

// Config projects cfg onto the wire. It copies only the allow-listed
// fields of api.Config, so no credential leaves the server.
// dockerAvailable is the cached docker MCP probe, nil while unknown.
func Config(cfg *config.Config, lastTriageMillis int64, dockerAvailable *bool) api.Config {
	out := api.Config{
		Models:               map[string]api.SelectedModel{},
		RecentModels:         map[string][]api.SelectedModel{},
		Providers:            []api.ConfigProvider{},
		MCP:                  []api.ConfigMCP{},
		IsConfigured:         cfg.IsConfigured(),
		LastPermissionTriage: lastTriageMillis,
		DockerMCPAvailable:   dockerAvailable,
	}
	for typ, m := range cfg.Models {
		out.Models[string(typ)] = SelectedModel(m)
	}
	for typ, list := range cfg.RecentModels {
		wire := []api.SelectedModel{}
		for _, m := range list {
			wire = append(wire, SelectedModel(m))
		}
		out.RecentModels[string(typ)] = wire
	}
	for p := range cfg.Providers.Seq() {
		out.Providers = append(out.Providers, provider(p))
	}
	slices.SortFunc(out.Providers, func(a, b api.ConfigProvider) int { return strings.Compare(a.ID, b.ID) })
	for _, m := range cfg.MCP.Sorted() {
		out.MCP = append(out.MCP, api.ConfigMCP{
			Name: m.Name, Type: string(m.MCP.Type), Disabled: m.MCP.Disabled, LazyDescription: m.MCP.LazyDescription,
			Route: string(m.MCP.Route), Auth: string(m.MCP.Auth),
			HasCredential: len(m.MCP.Headers) > 0 || len(m.MCP.Env) > 0 || m.MCP.ClientSecret != "",
		})
	}
	if cfg.Options != nil {
		out.Options = options(cfg.Options)
	}
	return out
}

func provider(p config.ProviderConfig) api.ConfigProvider {
	return api.ConfigProvider{
		ID: p.ID, Name: p.Name, Type: string(p.Type), AuthMode: string(p.AuthMode), Disable: p.Disable,
		Models: models(p.Models), ChatGPTModels: models(p.ChatGPTModels), GrokModels: models(p.GrokModels),
		APIKeySet: p.APIKey != "", SignedIn: p.OAuthToken != nil,
		HasCredential: p.APIKey != "" || p.OAuthToken != nil,
	}
}

func models(in []catwalk.Model) []api.Model {
	if in == nil {
		return nil
	}
	out := []api.Model{}
	for _, m := range in {
		out = append(out, api.Model{
			ID: m.ID, Name: m.Name, CostPer1MIn: m.CostPer1MIn, CostPer1MOut: m.CostPer1MOut,
			CostPer1MInCached: m.CostPer1MInCached, CostPer1MOutCached: m.CostPer1MOutCached,
			ContextWindow: m.ContextWindow, DefaultMaxTokens: m.DefaultMaxTokens, CanReason: m.CanReason,
			ReasoningLevels: m.ReasoningLevels, DefaultReasoningEffort: m.DefaultReasoningEffort,
			SupportsImages: m.SupportsImages,
		})
	}
	return out
}

func options(o *config.Options) api.ConfigOptions {
	out := api.ConfigOptions{
		Progress: o.Progress, DisableNotifications: o.DisableNotifications,
		DisabledSkills: o.DisabledSkills, ExpandedTools: o.ExpandedTools,
		BranchSummaryOffer: string(o.BranchSummaryOffer()), ProjectDirectory: o.ProjectDirectory,
		InitializeAs: o.InitializeAs, DisableProviderAutoUpdate: o.DisableProviderAutoUpdate,
		DisableDefaultProviders: o.DisableDefaultProviders,
	}
	if t := o.TUI; t != nil {
		out.TUI = api.ConfigTUI{
			CompactMode: t.CompactMode, DiffMode: t.DiffMode, Transparent: t.Transparent, Mouse: t.Mouse,
			Diagrams: t.Diagrams, CompletionsMaxDepth: t.Completions.MaxDepth, CompletionsMaxItems: t.Completions.MaxItems,
			ExpandActions: t.ExpandActions,
		}
	}
	return out
}

// SelectedModel converts a model choice to its wire form, leaving out its
// provider options.
func SelectedModel(m config.SelectedModel) api.SelectedModel {
	return api.SelectedModel{
		Model: m.Model, Provider: m.Provider, Variant: m.Variant, ReasoningEffort: m.ReasoningEffort, Think: m.Think,
		MaxTokens: m.MaxTokens, Temperature: m.Temperature, TopP: m.TopP, TopK: m.TopK,
		FrequencyPenalty: m.FrequencyPenalty, PresencePenalty: m.PresencePenalty,
	}
}

func FromSelectedModel(m api.SelectedModel) config.SelectedModel {
	return config.SelectedModel{
		Model: m.Model, Provider: m.Provider, Variant: m.Variant, ReasoningEffort: m.ReasoningEffort, Think: m.Think,
		MaxTokens: m.MaxTokens, Temperature: m.Temperature, TopP: m.TopP, TopK: m.TopK,
		FrequencyPenalty: m.FrequencyPenalty, PresencePenalty: m.PresencePenalty,
	}
}

// FromConfig rebuilds a config from its projection, for a client that
// reads it through config.Config's methods. Credentials are absent: the
// caller marks the providers that hold them.
func FromConfig(c api.Config) *config.Config {
	cfg := &config.Config{
		Models:               map[config.SelectedModelType]config.SelectedModel{},
		RecentModels:         map[config.SelectedModelType][]config.SelectedModel{},
		LastPermissionTriage: c.LastPermissionTriage / 1000,
		Providers:            csync.NewMap[string, config.ProviderConfig](),
		MCP:                  config.MCPs{},
		Options:              fromOptions(c.Options),
	}
	for typ, m := range c.Models {
		cfg.Models[config.SelectedModelType(typ)] = FromSelectedModel(m)
	}
	for typ, list := range c.RecentModels {
		models := []config.SelectedModel{}
		for _, m := range list {
			models = append(models, FromSelectedModel(m))
		}
		cfg.RecentModels[config.SelectedModelType(typ)] = models
	}
	for _, p := range c.Providers {
		cfg.Providers.Set(p.ID, config.ProviderConfig{
			ID: p.ID, Name: p.Name, Type: catwalk.Type(p.Type), AuthMode: config.AuthMode(p.AuthMode), Disable: p.Disable,
			Models: fromModels(p.Models), ChatGPTModels: fromModels(p.ChatGPTModels), GrokModels: fromModels(p.GrokModels),
		})
	}
	for _, m := range c.MCP {
		cfg.MCP[m.Name] = config.MCPConfig{
			Type: config.MCPType(m.Type), Disabled: m.Disabled, LazyDescription: m.LazyDescription,
			Route: config.MCPRoute(m.Route), Auth: config.MCPAuthType(m.Auth),
		}
	}
	return cfg
}

func fromModels(in []api.Model) []catwalk.Model {
	if in == nil {
		return nil
	}
	out := []catwalk.Model{}
	for _, m := range in {
		out = append(out, catwalk.Model{
			ID: m.ID, Name: m.Name, CostPer1MIn: m.CostPer1MIn, CostPer1MOut: m.CostPer1MOut,
			CostPer1MInCached: m.CostPer1MInCached, CostPer1MOutCached: m.CostPer1MOutCached,
			ContextWindow: m.ContextWindow, DefaultMaxTokens: m.DefaultMaxTokens, CanReason: m.CanReason,
			ReasoningLevels: m.ReasoningLevels, DefaultReasoningEffort: m.DefaultReasoningEffort,
			SupportsImages: m.SupportsImages,
		})
	}
	return out
}

func fromOptions(o api.ConfigOptions) *config.Options {
	return &config.Options{
		TUI: &config.TUIOptions{
			CompactMode: o.TUI.CompactMode, DiffMode: o.TUI.DiffMode, Transparent: o.TUI.Transparent,
			Mouse: o.TUI.Mouse, Diagrams: o.TUI.Diagrams, ExpandActions: o.TUI.ExpandActions,
			Completions: config.Completions{MaxDepth: o.TUI.CompletionsMaxDepth, MaxItems: o.TUI.CompletionsMaxItems},
		},
		Progress: o.Progress, DisableNotifications: o.DisableNotifications,
		DisabledSkills: o.DisabledSkills, ExpandedTools: o.ExpandedTools,
		BranchSummary:    &config.BranchSummaryOptions{Offer: config.BranchSummaryOffer(o.BranchSummaryOffer)},
		ProjectDirectory: o.ProjectDirectory, InitializeAs: o.InitializeAs,
		DisableProviderAutoUpdate: o.DisableProviderAutoUpdate, DisableDefaultProviders: o.DisableDefaultProviders,
	}
}

// Links is cfg's options.links as the GUI reads it, or nil when unset.
func Links(cfg *config.Config) *api.Links {
	if cfg == nil || cfg.Options == nil || cfg.Options.Links == nil {
		return nil
	}
	o := cfg.Options.Links
	return &api.Links{GitHubOwners: o.GitHubOwners, LinearWorkspace: o.LinearWorkspace, LinearTeams: o.LinearTeams}
}
