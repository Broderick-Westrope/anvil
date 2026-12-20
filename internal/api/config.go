package api

// Config event types.
const (
	EventConfigChanged   = "config.changed"
	EventCommandsChanged = "commands.changed"
)

// Config is the config projection: the settings clients read, and never a
// credential. It is an allow-list, so a config field reaches the wire only
// when it is added here on purpose.
type Config struct {
	// Models are the selected models by type (large, small).
	Models       map[string]SelectedModel   `json:"models"`
	RecentModels map[string][]SelectedModel `json:"recent_models"`
	// Providers are the configured providers, by ID.
	Providers []ConfigProvider `json:"providers"`
	// MCP are the configured MCP servers, by name.
	MCP     []ConfigMCP   `json:"mcp"`
	Options ConfigOptions `json:"options"`
	// IsConfigured is true when at least one provider is enabled.
	IsConfigured bool `json:"is_configured"`
	// LastPermissionTriage is when permission triage last ran, in Unix ms,
	// or 0 if never.
	LastPermissionTriage int64 `json:"last_permission_triage,omitempty"`
	// DockerMCPAvailable is whether the server's docker offers the MCP
	// catalogue, or absent while unknown.
	DockerMCPAvailable *bool `json:"docker_mcp_available,omitempty"`
}

// SelectedModel is a model choice. Provider-specific options stay on the
// server.
type SelectedModel struct {
	Model            string   `json:"model"`
	Provider         string   `json:"provider"`
	Variant          string   `json:"variant,omitempty"`
	ReasoningEffort  string   `json:"reasoning_effort,omitempty"`
	Think            bool     `json:"think,omitempty"`
	MaxTokens        int64    `json:"max_tokens,omitempty"`
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"top_p,omitempty"`
	TopK             *int64   `json:"top_k,omitempty"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty"`
}

// ConfigProvider is a configured provider without its credentials.
type ConfigProvider struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	AuthMode string `json:"auth_mode,omitempty"`
	Disable  bool   `json:"disable,omitempty"`
	// Models is the API-key catalogue; ChatGPTModels and GrokModels are
	// the subscription catalogues a sign-in grants.
	Models        []Model `json:"models"`
	ChatGPTModels []Model `json:"chatgpt_models,omitempty"`
	GrokModels    []Model `json:"grok_models,omitempty"`
	// APIKeySet is true when an api_key is configured. It may be a
	// template that doesn't resolve; provider.has_key resolves it.
	APIKeySet bool `json:"api_key_set"`
	// SignedIn is true when the provider holds an OAuth token.
	SignedIn      bool `json:"signed_in"`
	HasCredential bool `json:"has_credential"`
}

// Model is a catalogue entry.
type Model struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	CostPer1MIn            float64  `json:"cost_per_1m_in"`
	CostPer1MOut           float64  `json:"cost_per_1m_out"`
	CostPer1MInCached      float64  `json:"cost_per_1m_in_cached"`
	CostPer1MOutCached     float64  `json:"cost_per_1m_out_cached"`
	ContextWindow          int64    `json:"context_window"`
	DefaultMaxTokens       int64    `json:"default_max_tokens"`
	CanReason              bool     `json:"can_reason"`
	ReasoningLevels        []string `json:"reasoning_levels,omitempty"`
	DefaultReasoningEffort string   `json:"default_reasoning_effort,omitempty"`
	SupportsImages         bool     `json:"supports_images"`
}

// ConfigMCP is a configured MCP server without its headers, environment
// or client secret.
type ConfigMCP struct {
	Name            string `json:"name"`
	Type            string `json:"type"`
	Disabled        bool   `json:"disabled,omitempty"`
	LazyDescription string `json:"lazy_description,omitempty"`
	Route           string `json:"route,omitempty"`
	Auth            string `json:"auth,omitempty"`
	// HasCredential is true when headers, env or a client secret are set.
	HasCredential bool `json:"has_credential"`
}

// ConfigOptions are the options clients read. Pointers are absent when
// unset, and the client applies the default.
type ConfigOptions struct {
	TUI                       ConfigTUI `json:"tui"`
	Progress                  *bool     `json:"progress,omitempty"`
	DisableNotifications      bool      `json:"disable_notifications,omitempty"`
	DisabledSkills            []string  `json:"disabled_skills,omitempty"`
	ExpandedTools             []string  `json:"expanded_tools,omitempty"`
	BranchSummaryOffer        string    `json:"branch_summary_offer"`
	ProjectDirectory          string    `json:"project_directory,omitempty"`
	InitializeAs              string    `json:"initialize_as,omitempty"`
	DisableProviderAutoUpdate bool      `json:"disable_provider_auto_update,omitempty"`
	DisableDefaultProviders   bool      `json:"disable_default_providers,omitempty"`
}

// ConfigTUI are the TUI's options.
type ConfigTUI struct {
	CompactMode         bool   `json:"compact_mode,omitempty"`
	DiffMode            string `json:"diff_mode,omitempty"`
	Transparent         *bool  `json:"transparent,omitempty"`
	Mouse               *bool  `json:"mouse,omitempty"`
	Diagrams            *bool  `json:"diagrams,omitempty"`
	CompletionsMaxDepth *int   `json:"completions_max_depth,omitempty"`
	CompletionsMaxItems *int   `json:"completions_max_items,omitempty"`
	ExpandActions       bool   `json:"expand_actions,omitempty"`
}

// ConfigWriteResult is the result of a config write: the projection after
// it, and the error of the model rebuild it caused, if that failed.
type ConfigWriteResult struct {
	Config       Config `json:"config"`
	RebuildError string `json:"rebuild_error,omitempty"`
}

// OAuthToken is a sign-in credential a client hands the server. It never
// travels the other way.
type OAuthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token,omitempty"`
	AccountID    string `json:"account_id,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
	ExpiresAt    int64  `json:"expires_at"`
}

// ProviderTestResult is provider.test's result.
type ProviderTestResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// ReloadReport is config.reload's result. Errors are their messages.
type ReloadReport struct {
	ConfigError     string          `json:"config_error,omitempty"`
	ApplyError      string          `json:"apply_error,omitempty"`
	PluginsError    string          `json:"plugins_error,omitempty"`
	Warnings        []PluginWarning `json:"warnings"`
	PluginsSkipped  bool            `json:"plugins_skipped,omitempty"`
	PluginsBusy     bool            `json:"plugins_busy,omitempty"`
	RestartRequired []string        `json:"restart_required,omitempty"`
}

// PluginWarning is a plugin that failed to load.
type PluginWarning struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// SkillList is skill.list's result: each skill file's discovery status,
// and the skills built into the server's binary.
type SkillList struct {
	States  []SkillState   `json:"states"`
	Builtin []SkillSummary `json:"builtin"`
	// Active are the active skills among States, with their instructions.
	Active []Skill `json:"active"`
}

// SkillSummary names a skill.
type SkillSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Skill is an active skill with its instructions.
type Skill struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	License       string `json:"license,omitempty"`
	Compatibility string `json:"compatibility,omitempty"`
	Unlisted      bool   `json:"unlisted,omitempty"`
	Instructions  string `json:"instructions"`
	Path          string `json:"path"`
	SkillFilePath string `json:"skill_file_path"`
	Source        string `json:"source,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
}

// Command is a slash command: a COMMAND.md file (kind "custom") or an MCP
// server's prompt (kind "mcp_prompt").
type Command struct {
	Kind         string            `json:"kind"`
	ID           string            `json:"id"`
	Name         string            `json:"name,omitempty"`
	Title        string            `json:"title,omitempty"`
	Description  string            `json:"description,omitempty"`
	ArgumentHint string            `json:"argument_hint,omitempty"`
	Skills       []string          `json:"skills,omitempty"`
	Content      string            `json:"content,omitempty"`
	Arguments    []CommandArgument `json:"arguments,omitempty"`
	// Source is "" for user, "project", or "plugin:<name>".
	Source      string   `json:"source,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	Location    string   `json:"location,omitempty"`
	Problems    []string `json:"problems,omitempty"`
	UserOnly    bool     `json:"user_only,omitempty"`
	ChiefFollow bool     `json:"chief_follow,omitempty"`
	Interactive bool     `json:"interactive,omitempty"`
	// PromptID and ClientID name an MCP prompt and its server.
	PromptID string `json:"prompt_id,omitempty"`
	ClientID string `json:"client_id,omitempty"`
}

// Command kinds.
const (
	CommandCustom    = "custom"
	CommandMCPPrompt = "mcp_prompt"
)

// CommandArgument is a command's named argument.
type CommandArgument struct {
	ID           string `json:"id"`
	Title        string `json:"title,omitempty"`
	Description  string `json:"description,omitempty"`
	DefaultValue string `json:"default_value,omitempty"`
	Required     bool   `json:"required,omitempty"`
}

// ProviderHasKey is provider.has_key's result.
type ProviderHasKey struct {
	HasKey bool `json:"has_key"`
}
