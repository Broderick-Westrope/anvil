package remote

// Methods the contract does not carry yet. Each records itself in
// NotCarried and returns zero values, or ErrNotCarried where it can fail.

import (
	"context"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func (w *Workspace) UpdateAgentModel(_ context.Context) error {
	w.missing("UpdateAgentModel")
	return errNotCarried("UpdateAgentModel")
}

func (w *Workspace) InitOrchestratorAgent(_ context.Context) error {
	w.missing("InitOrchestratorAgent")
	return errNotCarried("InitOrchestratorAgent")
}

func (w *Workspace) PermissionLastTriage() time.Time {
	w.missing("PermissionLastTriage")
	return time.Time{}
}

func (w *Workspace) UpdatePreferredModel(_ config.Scope, _ config.SelectedModelType, _ config.SelectedModel) error {
	w.missing("UpdatePreferredModel")
	return errNotCarried("UpdatePreferredModel")
}

func (w *Workspace) SetCompactMode(_ config.Scope, _ bool) error {
	w.missing("SetCompactMode")
	return errNotCarried("SetCompactMode")
}

func (w *Workspace) SetTransparentBackground(_ config.Scope, _ bool) error {
	w.missing("SetTransparentBackground")
	return errNotCarried("SetTransparentBackground")
}

func (w *Workspace) SetProviderAPIKey(_ config.Scope, _ string, _ any) error {
	w.missing("SetProviderAPIKey")
	return errNotCarried("SetProviderAPIKey")
}

func (w *Workspace) SetConfigField(_ config.Scope, _ string, _ any) error {
	w.missing("SetConfigField")
	return errNotCarried("SetConfigField")
}

func (w *Workspace) RemoveConfigField(_ config.Scope, _ string) error {
	w.missing("RemoveConfigField")
	return errNotCarried("RemoveConfigField")
}

func (w *Workspace) RefreshOAuthToken(_ context.Context, _ config.Scope, _ string) error {
	w.missing("RefreshOAuthToken")
	return errNotCarried("RefreshOAuthToken")
}

func (w *Workspace) ReloadConfigAndPlugins(_ context.Context) workspace.ReloadReport {
	w.missing("ReloadConfigAndPlugins")
	return workspace.ReloadReport{}
}

func (w *Workspace) SkillStates() []*skills.SkillState {
	w.missing("SkillStates")
	return nil
}

func (w *Workspace) ActiveSkillByName(_ string) *skills.Skill {
	w.missing("ActiveSkillByName")
	return nil
}
