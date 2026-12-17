package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"charm.land/catwalk/pkg/catwalk"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// configMethods carries the config projection, config writes and the
// skill and command catalogues.
func (s *Server) configMethods() map[string]method {
	read := func(fn func(context.Context, *callContext, json.RawMessage) (any, error)) method {
		return method{fn: fn, agentAllowed: true}
	}
	return map[string]method{
		"config.get":   read(handle(s.configGet)),
		"skill.list":   read(handle(s.skillList)),
		"skill.get":    read(handle(s.skillGet)),
		"command.list": read(handle(s.commandList)),

		"config.set":              {fn: handle(s.configSet), mutates: true},
		"model.set_preferred":     {fn: handle(s.modelSetPreferred), mutates: true},
		"provider.set_credential": {fn: handle(s.providerSetCredential), mutates: true},
		"provider.has_key":        {fn: handle(s.providerHasKey)},
		"provider.test":           {fn: handle(s.providerTest)},
		"config.reload":           {fn: handle(s.configReload), mutates: true},
		"agent.init":              {fn: handle(s.agentInit), mutates: true},
	}
}

type (
	skillRef struct {
		Name string `json:"name"`
	}
	providerRef struct {
		Provider string `json:"provider"`
	}
	configSetParams struct {
		Scope string          `json:"scope"`
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	credentialParams struct {
		Scope      string          `json:"scope"`
		Provider   string          `json:"provider"`
		APIKey     string          `json:"api_key"`
		OAuthToken *api.OAuthToken `json:"oauth_token"`
	}
	providerTestParams struct {
		Provider string `json:"provider"`
		// APIKey is a key to try instead of the configured one.
		APIKey string `json:"api_key"`
	}
	modelSetParams struct {
		Scope string            `json:"scope"`
		Type  string            `json:"type"`
		Model api.SelectedModel `json:"model"`
	}
)

var configScopes = map[string]config.Scope{"global": config.ScopeGlobal, "workspace": config.ScopeWorkspace}

func parseScope(name string) (config.Scope, error) {
	scope, ok := configScopes[name]
	if !ok {
		return 0, &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("scope %q is neither global nor workspace", name)}
	}
	return scope, nil
}

// configSetting is a key config.set accepts: how its value is checked and
// written, and whether writing it changes the models the agent runs on.
type configSetting struct {
	write   func(ws *workspace.AppWorkspace, scope config.Scope, key string, value json.RawMessage) error
	rebuild bool
}

// fixedSettings are the allow-listed keys without a variable part: exactly
// what the UI writes today.
var fixedSettings = map[string]configSetting{
	"options.tui.compact_mode": boolSetting(func(ws *workspace.AppWorkspace, scope config.Scope, _ string, v bool) error {
		return ws.SetCompactMode(scope, v)
	}),
	"options.tui.transparent": boolSetting(func(ws *workspace.AppWorkspace, scope config.Scope, _ string, v bool) error {
		return ws.SetTransparentBackground(scope, v)
	}),
	"options.tui.mouse":             boolSetting(setField[bool]),
	"options.disable_notifications": boolSetting(setField[bool]),
}

var (
	authModes = map[string]bool{string(config.AuthModeAuto): true, string(config.AuthModeOAuth): true, string(config.AuthModeAPIKey): true}
	// providerID keeps a provider ID from reaching into another key: the
	// store writes keys as sjson paths, where dots and wildcards mean more.
	providerID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	modelTypes = map[string]bool{string(config.SelectedModelTypeLarge): true, string(config.SelectedModelTypeSmall): true}
)

// settingFor returns the setting for key, or false when config.set must
// refuse it.
func settingFor(key string) (configSetting, bool) {
	if setting, ok := fixedSettings[key]; ok {
		return setting, true
	}
	parts := strings.Split(key, ".")
	switch {
	case len(parts) == 3 && parts[0] == "providers" && providerID.MatchString(parts[1]) && parts[2] == "auth_mode":
		return configSetting{write: writeAuthMode, rebuild: true}, true
	case len(parts) == 2 && parts[0] == "recent_models" && modelTypes[parts[1]]:
		return configSetting{write: writeRecentModels}, true
	}
	return configSetting{}, false
}

func boolSetting(set func(ws *workspace.AppWorkspace, scope config.Scope, key string, v bool) error) configSetting {
	return configSetting{write: func(ws *workspace.AppWorkspace, scope config.Scope, key string, raw json.RawMessage) error {
		var v *bool
		if err := json.Unmarshal(raw, &v); err != nil || v == nil {
			return badValue(key, "true or false")
		}
		return set(ws, scope, key, *v)
	}}
}

func setField[T any](ws *workspace.AppWorkspace, scope config.Scope, key string, v T) error {
	return ws.SetConfigField(scope, key, v)
}

func writeAuthMode(ws *workspace.AppWorkspace, scope config.Scope, key string, raw json.RawMessage) error {
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil || !authModes[mode] {
		return badValue(key, `"", "oauth" or "api-key"`)
	}
	return ws.SetConfigField(scope, key, mode)
}

func writeRecentModels(ws *workspace.AppWorkspace, scope config.Scope, key string, raw json.RawMessage) error {
	var wire []api.SelectedModel
	if err := json.Unmarshal(raw, &wire); err != nil {
		return badValue(key, "a list of models")
	}
	current := ws.Config().RecentModels[config.SelectedModelType(strings.TrimPrefix(key, "recent_models."))]
	models := make([]config.SelectedModel, 0, len(wire))
	for _, m := range wire {
		models = append(models, keepProviderOptions(current, apiconv.FromSelectedModel(m)))
	}
	return ws.SetConfigField(scope, key, models)
}

// keepProviderOptions gives m the provider options of the same model in
// current. The projection leaves provider options out, so a client writing
// back a model it read would otherwise drop them.
func keepProviderOptions(current []config.SelectedModel, m config.SelectedModel) config.SelectedModel {
	for _, c := range current {
		if c.Provider == m.Provider && c.Model == m.Model {
			m.ProviderOptions = c.ProviderOptions
			break
		}
	}
	return m
}

func badValue(key, want string) error {
	return &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("%s takes %s", key, want)}
}

func (s *Server) configSet(ctx context.Context, _ *callContext, p configSetParams) (api.ConfigWriteResult, error) {
	setting, ok := settingFor(p.Key)
	if !ok {
		return api.ConfigWriteResult{}, &api.Error{Reason: api.ReasonForbidden, Message: fmt.Sprintf("config.set doesn't take %q; see the allow-list in the contract", p.Key)}
	}
	scope, err := parseScope(p.Scope)
	if err != nil {
		return api.ConfigWriteResult{}, err
	}
	if err := setting.write(s.ws, scope, p.Key, p.Value); err != nil {
		return api.ConfigWriteResult{}, err
	}
	return s.configWritten(ctx, setting.rebuild), nil
}

func (s *Server) modelSetPreferred(ctx context.Context, _ *callContext, p modelSetParams) (api.ConfigWriteResult, error) {
	if !modelTypes[p.Type] {
		return api.ConfigWriteResult{}, &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("model type %q is neither large nor small", p.Type)}
	}
	scope, err := parseScope(p.Scope)
	if err != nil {
		return api.ConfigWriteResult{}, err
	}
	typ := config.SelectedModelType(p.Type)
	current := s.ws.Config().Models[typ]
	model := keepProviderOptions([]config.SelectedModel{current}, apiconv.FromSelectedModel(p.Model))
	if err := s.ws.UpdatePreferredModel(scope, typ, model); err != nil {
		return api.ConfigWriteResult{}, err
	}
	return s.configWritten(ctx, true), nil
}

// configWritten follows a config write: it rebuilds the agent's models
// when the write changed them, publishes config.changed, and reports both.
// A rebuild waits for onboarding to start the agent.
func (s *Server) configWritten(ctx context.Context, rebuild bool) api.ConfigWriteResult {
	var res api.ConfigWriteResult
	if rebuild && s.ws.AgentIsReady() {
		if err := s.ws.UpdateAgentModel(ctx); err != nil {
			res.RebuildError = err.Error()
		}
	}
	res.Config = s.publishConfig()
	return res
}

// publishConfig records config.changed with the current projection and
// returns it. Config writes call it, and so should any other call that
// changes the config.
func (s *Server) publishConfig() api.Config {
	c := s.configProjection()
	s.rec.record(api.EventConfigChanged, api.ClassState, api.ScopeProject, "config", c)
	return c
}

func (s *Server) configGet(context.Context, *callContext, empty) (api.Config, error) {
	return s.configProjection(), nil
}

// providerHasKey resolves the provider's api_key on the server, which may
// expand a template such as $OPENAI_API_KEY. The key itself never leaves.
func (s *Server) providerHasKey(_ context.Context, _ *callContext, p providerRef) (api.ProviderHasKey, error) {
	pc, ok := s.ws.Config().Providers.Get(p.Provider)
	return api.ProviderHasKey{HasKey: ok && pc.HasAPIKey(s.ws.Resolver())}, nil
}

// providerSetCredential stores a credential and never returns it.
func (s *Server) providerSetCredential(ctx context.Context, _ *callContext, p credentialParams) (api.ConfigWriteResult, error) {
	if !providerID.MatchString(p.Provider) {
		return api.ConfigWriteResult{}, &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("%q is not a provider ID", p.Provider)}
	}
	scope, err := parseScope(p.Scope)
	if err != nil {
		return api.ConfigWriteResult{}, err
	}
	var credential any
	switch {
	case p.APIKey != "" && p.OAuthToken == nil:
		credential = p.APIKey
	case p.APIKey == "" && p.OAuthToken != nil:
		t := p.OAuthToken
		credential = &oauth.Token{
			AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, IDToken: t.IDToken, AccountID: t.AccountID,
			ExpiresIn: t.ExpiresIn, ExpiresAt: t.ExpiresAt,
		}
	default:
		return api.ConfigWriteResult{}, &api.Error{Reason: api.ReasonBadRequest, Message: "provider.set_credential takes exactly one of api_key and oauth_token"}
	}
	if err := s.ws.SetProviderAPIKey(scope, p.Provider, credential); err != nil {
		return api.ConfigWriteResult{}, err
	}
	return s.configWritten(ctx, true), nil
}

// providerTest probes the provider with its configured key, or with the
// given one, from the server. A known provider that isn't configured yet
// can be tested with a given key, as onboarding does.
func (s *Server) providerTest(_ context.Context, _ *callContext, p providerTestParams) (api.ProviderTestResult, error) {
	pc, ok := s.ws.Config().Providers.Get(p.Provider)
	if !ok {
		known := s.ws.Store().KnownProviders()
		i := slices.IndexFunc(known, func(k catwalk.Provider) bool { return string(k.ID) == p.Provider })
		if i < 0 {
			return api.ProviderTestResult{}, &api.Error{Reason: api.ReasonNotFound, Message: fmt.Sprintf("no provider %q", p.Provider)}
		}
		pc = config.ProviderConfig{ID: p.Provider, Name: known[i].Name, Type: known[i].Type, BaseURL: known[i].APIEndpoint}
	}
	if p.APIKey != "" {
		pc.APIKey = p.APIKey
	}
	resolver := s.ws.Resolver()
	err := pc.TestConnection(resolver)
	if err == nil {
		return api.ProviderTestResult{OK: true}, nil
	}
	msg := err.Error()
	// Some probes carry the key in their URL, which a failed request
	// quotes.
	if key, rerr := resolver.ResolveValue(pc.APIKey); rerr == nil && key != "" {
		msg = strings.ReplaceAll(msg, key, "[key]")
		msg = strings.ReplaceAll(msg, url.QueryEscape(key), "[key]")
	}
	return api.ProviderTestResult{Error: msg}, nil
}

func (s *Server) configReload(ctx context.Context, _ *callContext, _ empty) (api.ReloadReport, error) {
	r := s.ws.ReloadConfigAndPlugins(ctx)
	report := api.ReloadReport{
		ConfigError: errString(r.ConfigErr), ApplyError: errString(r.ApplyErr), PluginsError: errString(r.PluginsErr),
		Warnings: make([]api.PluginWarning, 0, len(r.PluginWarnings)), PluginsSkipped: r.PluginsSkipped,
		PluginsBusy: r.PluginsBusy, RestartRequired: r.RestartRequired,
	}
	for _, w := range r.PluginWarnings {
		report.Warnings = append(report.Warnings, api.PluginWarning{Path: w.Path, Error: errString(w.Err)})
	}
	s.publishConfig()
	if r.PluginsErr == nil && !r.PluginsSkipped && !r.PluginsBusy {
		s.publishCommands()
	}
	return report, nil
}

// agentInit starts the agent once onboarding has chosen a model.
func (s *Server) agentInit(ctx context.Context, _ *callContext, _ empty) (empty, error) {
	s.ws.Store().SetupAgents()
	return empty{}, s.ws.InitOrchestratorAgent(ctx)
}

// skillList returns the agent's skill discovery states, or the latest
// discovery's before the agent starts, with the skills built into the
// binary, which the UI lists whatever discovery found.
func (s *Server) skillList(context.Context, *callContext, empty) (api.SkillList, error) {
	states := s.ws.SkillStates()
	if states == nil {
		states = skills.GetLatestStates()
	}
	list := api.SkillList{States: apiconv.SkillStates(states), Builtin: []api.SkillSummary{}}
	for _, b := range skills.DiscoverBuiltin() {
		list.Builtin = append(list.Builtin, api.SkillSummary{Name: b.Name, Description: b.Description})
	}
	return list, nil
}

func (s *Server) skillGet(_ context.Context, _ *callContext, p skillRef) (api.Skill, error) {
	skill := s.ws.ActiveSkillByName(p.Name)
	if skill == nil {
		return api.Skill{}, &api.Error{Reason: api.ReasonNotFound, Message: fmt.Sprintf("no active skill %q", p.Name)}
	}
	return apiconv.Skill(skill), nil
}

func (s *Server) commandList(context.Context, *callContext, empty) ([]api.Command, error) {
	return s.commands()
}

// commands reads the user, project and plugin COMMAND.md files this
// process sees, and its MCP servers' prompts.
func (s *Server) commands() ([]api.Command, error) {
	custom, err := commands.LoadAllCommands(s.ws.Config(), nil)
	if err != nil {
		return nil, err
	}
	return apiconv.Commands(custom, mcp.PromptCommands()), nil
}

// publishCommands records commands.changed with the commands as they are
// now. A reload that re-read plugins calls it, and so should anything else
// that changes the commands or MCP prompts.
func (s *Server) publishCommands() {
	cmds, err := s.commands()
	if err != nil {
		slog.Warn("Failed to read commands for the api journal", "error", err)
		return
	}
	s.rec.record(api.EventCommandsChanged, api.ClassState, api.ScopeProject, "commands", cmds)
}

// configProjection is the config as clients see it, for config.get, the
// config.changed event and the project snapshot.
func (s *Server) configProjection() api.Config {
	var triage int64
	if t := s.ws.PermissionLastTriage(); !t.IsZero() {
		triage = t.UnixMilli()
	}
	var docker *bool
	if available, known := config.DockerMCPAvailabilityCached(); known {
		docker = &available
	}
	return apiconv.Config(s.ws.Config(), triage, docker)
}
