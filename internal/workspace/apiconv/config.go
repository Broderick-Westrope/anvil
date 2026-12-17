package apiconv

import (
	"slices"
	"strings"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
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
		wire := make([]api.SelectedModel, 0, len(list))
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
	out := make([]api.Model, 0, len(in))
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

// FromSelectedModel converts a wire model choice back.
func FromSelectedModel(m api.SelectedModel) config.SelectedModel {
	return config.SelectedModel{
		Model: m.Model, Provider: m.Provider, Variant: m.Variant, ReasoningEffort: m.ReasoningEffort, Think: m.Think,
		MaxTokens: m.MaxTokens, Temperature: m.Temperature, TopP: m.TopP, TopK: m.TopK,
		FrequencyPenalty: m.FrequencyPenalty, PresencePenalty: m.PresencePenalty,
	}
}
