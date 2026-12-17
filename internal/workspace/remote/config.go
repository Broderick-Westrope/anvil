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
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// ErrDropped is returned by Workspace methods the contract leaves out on
// purpose, because nothing in the UI calls them.
var ErrDropped = errors.New("dropped from the anvil serve contract")

// attachedKeyPrefix stands in for a provider's api_key in the attached
// config. The key stays on the server; the attached resolver asks the
// server whether it resolves.
const attachedKeyPrefix = "anvil-attached-key:"

// configStates holds each attached workspace's copy of the server's
// config, keyed by *Workspace.
var configStates sync.Map

// configState is an attached workspace's copy of the server's config.
type configState struct {
	mu  sync.Mutex
	cfg *config.Config
	// rebuildErr is the last write's model rebuild error, which
	// UpdateAgentModel reports.
	rebuildErr error
}

func (w *Workspace) configState() *configState {
	v, _ := configStates.LoadOrStore(w, &configState{})
	return v.(*configState)
}

// Config returns the server's config projection, fetched on first use and
// replaced by each write's result and each config.changed event. Fields
// off the projection are empty, credentials included.
func (w *Workspace) Config() *config.Config {
	st := w.configState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cfg != nil {
		return st.cfg
	}
	var c api.Config
	if _, err := w.c.Call(context.Background(), "config.get", nil, &c); err != nil {
		slog.Warn("Failed to read the attached instance's config", "error", err)
		return apiconv.FromConfig(api.Config{})
	}
	st.cfg = attachedConfig(c)
	return st.cfg
}

// setConfig replaces the attached copy of the server's config.
func (w *Workspace) setConfig(c api.Config) {
	st := w.configState()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.cfg = attachedConfig(c)
}

// applyConfig takes a config.changed event into the attached copy.
func (w *Workspace) applyConfig(ev api.Event) []tea.Msg {
	var c api.Config
	if json.Unmarshal(ev.Data, &c) == nil {
		w.setConfig(c)
	}
	return nil
}

// attachedConfig rebuilds the config from c, marking the providers that
// hold credentials the way the UI checks for them: a non-nil OAuth token,
// and an api_key the attached resolver recognises.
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
	if _, err := r.w.c.Call(context.Background(), "provider.has_key", map[string]any{"provider": providerID}, &got); err != nil {
		return "", err
	}
	if !got.HasKey {
		return "", nil
	}
	return value, nil
}

// wireScopes names each config scope on the wire.
var wireScopes = map[config.Scope]string{config.ScopeGlobal: "global", config.ScopeWorkspace: "workspace"}

// configWrite makes a config write and takes the config in its result,
// keeping the result's rebuild error for UpdateAgentModel. The result
// carries the config, so it doesn't wait for the stream.
func (w *Workspace) configWrite(method string, params any) error {
	var res api.ConfigWriteResult
	if _, err := w.c.Call(context.Background(), method, params, &res); err != nil {
		return err
	}
	st := w.configState()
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
	st := w.configState()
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
// reads the config again.
func (w *Workspace) ReloadConfigAndPlugins(ctx context.Context) workspace.ReloadReport {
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

// PermissionLastTriage reads the projection's last_permission_triage.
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

func (w *Workspace) SkillStates() []*skills.SkillState {
	var list api.SkillList
	if _, err := w.c.Call(context.Background(), "skill.list", nil, &list); err != nil {
		slog.Warn("Failed to read the attached instance's skills", "error", err)
		return nil
	}
	return apiconv.FromSkillStates(list.States)
}

// ActiveSkillByName fetches the skill with its instructions, or returns
// nil when the server has no active skill by that name.
func (w *Workspace) ActiveSkillByName(name string) *skills.Skill {
	var skill api.Skill
	if _, err := w.c.Call(context.Background(), "skill.get", map[string]any{"name": name}, &skill); err != nil {
		return nil
	}
	return apiconv.FromSkill(skill)
}
