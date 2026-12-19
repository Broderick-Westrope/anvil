package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// ErrDropped is returned by Workspace methods the contract leaves out on
// purpose, because nothing in the UI calls them.
var ErrDropped = errors.New("dropped from the anvil serve contract")

const attachedKeyPrefix = "anvil-attached-key:"

type configState struct {
	mu         sync.Mutex
	cfg        *config.Config
	rebuildErr error
}

// Config returns the server's config projection, fetched on first use and
// replaced by each write's result and each config.changed event. Fields
// off the projection are empty, credentials included.
func (w *Workspace) Config() *config.Config {
	st := &w.cfg
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cfg != nil {
		return st.cfg
	}
	var c api.Config
	if err := w.read("config.get", nil, &c); err != nil {
		slog.Warn("Failed to read the attached instance's config", "error", err)
		return apiconv.FromConfig(api.Config{})
	}
	st.cfg = attachedConfig(c)
	return st.cfg
}

func (w *Workspace) setConfig(c api.Config) {
	st := &w.cfg
	st.mu.Lock()
	defer st.mu.Unlock()
	st.cfg = attachedConfig(c)
}

func (w *Workspace) applyConfig(ev api.Event) []tea.Msg {
	var c api.Config
	if json.Unmarshal(ev.Data, &c) != nil {
		return nil
	}
	w.setConfig(c)
	return []tea.Msg{instanceChanged()}
}

// instanceChanged tells the TUI to redraw what it shows of config and the
// instance.
func instanceChanged() tea.Msg {
	return pubsub.Event[workspace.InstanceChanged]{Type: pubsub.UpdatedEvent}
}

func attachedConfig(c api.Config) *config.Config {
	cfg := apiconv.FromConfig(c)
	for _, p := range c.Providers {
		pc, _ := cfg.Providers.Get(p.ID)
		if p.APIKeySet {
			pc.APIKey = attachedKeyPrefix + p.ID
		}
		if p.SignedIn {
			pc.OAuthToken = &oauth.Token{}
		}
		cfg.Providers.Set(p.ID, pc)
	}
	return cfg
}

// Resolver returns a resolver that never sees the server's secrets: it
// answers for an attached config's api_key from provider.has_key, and
// returns anything else unchanged. The API key dialog tests a typed key
// with it on this host, so a typed $VAR is not expanded.
func (w *Workspace) Resolver() config.VariableResolver { return attachedResolver{w: w} }

type attachedResolver struct{ w *Workspace }

func (r attachedResolver) ResolveValue(value string) (string, error) {
	providerID, ok := strings.CutPrefix(value, attachedKeyPrefix)
	if !ok {
		return value, nil
	}
	var got api.ProviderHasKey
	if err := r.w.callWithin(r.w.deadlines.write, "provider.has_key", map[string]any{"provider": providerID}, &got); err != nil {
		return "", err
	}
	if !got.HasKey {
		return "", nil
	}
	return value, nil
}

var wireScopes = map[config.Scope]string{config.ScopeGlobal: "global", config.ScopeWorkspace: "workspace"}

func (w *Workspace) configWrite(method string, params any) error {
	return w.configWriteWithin(w.deadlines.write, method, params)
}

func (w *Workspace) configWriteWithin(timeout time.Duration, method string, params any) error {
	var res api.ConfigWriteResult
	if err := w.callWithin(timeout, method, params, &res); err != nil {
		return err
	}
	st := &w.cfg
	st.mu.Lock()
	defer st.mu.Unlock()
	st.cfg = attachedConfig(res.Config)
	st.rebuildErr = errorOf(res.RebuildError)
	return nil
}

func (w *Workspace) SetConfigField(scope config.Scope, key string, value any) error {
	return w.configWrite("config.set", map[string]any{"scope": wireScopes[scope], "key": key, "value": value})
}

func (w *Workspace) SetCompactMode(scope config.Scope, enabled bool) error {
	return w.SetConfigField(scope, "options.tui.compact_mode", enabled)
}

func (w *Workspace) SetExpandActions(scope config.Scope, enabled bool) error {
	return w.SetConfigField(scope, "options.tui.expand_actions", enabled)
}

func (w *Workspace) SetTransparentBackground(scope config.Scope, enabled bool) error {
	return w.SetConfigField(scope, "options.tui.transparent", enabled)
}

func (w *Workspace) UpdatePreferredModel(scope config.Scope, modelType config.SelectedModelType, model config.SelectedModel) error {
	return w.configWrite("model.set_preferred", map[string]any{
		"scope": wireScopes[scope], "type": string(modelType), "model": apiconv.SelectedModel(model),
	})
}

// UpdateAgentModel rebuilds nothing: the server rebuilds after each write
// that needs it. It reports the last write's rebuild error, which is where
// the UI looks for one.
func (w *Workspace) UpdateAgentModel(context.Context) error {
	st := &w.cfg
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.rebuildErr
}

// SetProviderAPIKey sends an API key (a string) or a sign-in (an
// *oauth.Token) to the server, which stores it and never sends it back.
func (w *Workspace) SetProviderAPIKey(scope config.Scope, providerID string, credential any) error {
	params := map[string]any{"scope": wireScopes[scope], "provider": providerID}
	switch v := credential.(type) {
	case string:
		params["api_key"] = v
	case *oauth.Token:
		params["oauth_token"] = api.OAuthToken{
			AccessToken: v.AccessToken, RefreshToken: v.RefreshToken, IDToken: v.IDToken, AccountID: v.AccountID,
			ExpiresIn: v.ExpiresIn, ExpiresAt: v.ExpiresAt,
		}
	default:
		return fmt.Errorf("unsupported credential type %T for provider %s", credential, providerID)
	}
	return w.configWrite("provider.set_credential", params)
}

// ReloadConfigAndPlugins reloads the server's config and plugins, then
// reads the config again. The commands read next are read afresh.
func (w *Workspace) ReloadConfigAndPlugins(ctx context.Context) workspace.ReloadReport {
	defer w.forgetCommands()
	var r api.ReloadReport
	if _, err := w.c.Call(ctx, "config.reload", nil, &r); err != nil {
		return workspace.ReloadReport{ConfigErr: err}
	}
	report := workspace.ReloadReport{
		ConfigErr: errorOf(r.ConfigError), ApplyErr: errorOf(r.ApplyError), PluginsErr: errorOf(r.PluginsError),
		PluginsSkipped: r.PluginsSkipped, PluginsBusy: r.PluginsBusy, RestartRequired: r.RestartRequired,
	}
	for _, pw := range r.Warnings {
		report.PluginWarnings = append(report.PluginWarnings, agent.PluginWarning{Path: pw.Path, Err: errorOf(pw.Error)})
	}
	var c api.Config
	if _, err := w.c.Call(ctx, "config.get", nil, &c); err == nil {
		w.setConfig(c)
	}
	return report
}

func (w *Workspace) InitOrchestratorAgent(ctx context.Context) error {
	_, err := w.c.Call(ctx, "agent.init", nil, nil)
	return err
}

func (w *Workspace) PermissionLastTriage() time.Time {
	sec := w.Config().LastPermissionTriage
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

func (w *Workspace) RemoveConfigField(config.Scope, string) error {
	return fmt.Errorf("RemoveConfigField: %w", ErrDropped)
}

func (w *Workspace) RefreshOAuthToken(context.Context, config.Scope, string) error {
	return fmt.Errorf("RefreshOAuthToken: %w", ErrDropped)
}

// Skills reads the server's skill list in one call, or none when it can't
// be read.
func (w *Workspace) Skills() workspace.SkillCatalog {
	var list api.SkillList
	if err := w.read("skill.list", nil, &list); err != nil {
		slog.Warn("Failed to read the attached instance's skills", "error", err)
		return workspace.SkillCatalog{}
	}
	c := workspace.SkillCatalog{States: apiconv.FromSkillStates(list.States)}
	for _, b := range list.Builtin {
		c.Builtin = append(c.Builtin, &skills.Skill{Name: b.Name, Description: b.Description})
	}
	for _, a := range list.Active {
		c.Active = append(c.Active, apiconv.FromSkill(a))
	}
	return c
}

// commandsShare is how long one command.list answers a load, while no
// event arrives: the TUI reads custom commands and MCP prompts in two Cmds
// after one commands.changed.
const commandsShare = time.Second

type commandsCache struct {
	mu      sync.Mutex
	ok      bool
	at      time.Time
	applied uint64
	custom  []commands.CustomCommand
	prompts []commands.MCPPrompt
}

// commands reads the server's commands, sharing one read between the
// calls of a load. Concurrent callers wait for the first one's read.
func (w *Workspace) commands() ([]commands.CustomCommand, []commands.MCPPrompt, error) {
	c := &w.cmds
	c.mu.Lock()
	defer c.mu.Unlock()
	w.mu.Lock()
	applied := w.applied
	w.mu.Unlock()
	if c.ok && c.applied == applied && time.Since(c.at) < commandsShare {
		return c.custom, c.prompts, nil
	}
	var list []api.Command
	if err := w.read("command.list", nil, &list); err != nil {
		return nil, nil, err
	}
	c.custom, c.prompts = apiconv.FromCommands(list)
	c.ok = true
	c.at = time.Now()
	c.applied = applied
	return c.custom, c.prompts, nil
}

func (w *Workspace) forgetCommands() {
	w.cmds.mu.Lock()
	defer w.cmds.mu.Unlock()
	w.cmds.ok = false
}

// CustomCommands lists the server's custom and plugin commands.
func (w *Workspace) CustomCommands() ([]commands.CustomCommand, error) {
	custom, _, err := w.commands()
	return custom, err
}

// MCPPromptCommands lists the server's MCP prompts as commands.
func (w *Workspace) MCPPromptCommands() []commands.MCPPrompt {
	_, prompts, err := w.commands()
	if err != nil {
		slog.Warn("Failed to read the attached instance's MCP prompts", "error", err)
		return nil
	}
	return prompts
}

// TestProviderAPIKey asks the server to try apiKey against provider, since
// the server is the host that will use it.
func (w *Workspace) TestProviderAPIKey(provider catwalk.Provider, apiKey string) error {
	var res api.ProviderTestResult
	params := map[string]any{"provider": string(provider.ID), "api_key": apiKey}
	if err := w.callWithin(w.deadlines.write, "provider.test", params, &res); err != nil {
		return err
	}
	if !res.OK {
		return errors.New(res.Error)
	}
	return nil
}

// ActiveSkillByName fetches the skill with its instructions, or returns
// nil when the server has no active skill by that name.
func (w *Workspace) ActiveSkillByName(name string) *skills.Skill {
	var skill api.Skill
	if err := w.read("skill.get", map[string]any{"name": name}, &skill); err != nil {
		return nil
	}
	return apiconv.FromSkill(skill)
}

// GetDefaultSmallModel returns the zero model when the call fails, as the
// signature leaves no room for an error.
func (w *Workspace) GetDefaultSmallModel(providerID string) config.SelectedModel {
	var got config.SelectedModel
	if err := w.read("model.default_small", map[string]any{"provider": providerID}, &got); err != nil {
		slog.Warn("Failed to read the attached default small model", "provider", providerID, "error", err)
	}
	return got
}

func (w *Workspace) InitializePrompt() (string, error) {
	var got struct {
		Prompt string `json:"prompt"`
	}
	if err := w.read("project.init_prompt", nil, &got); err != nil {
		return "", err
	}
	return got.Prompt, nil
}
