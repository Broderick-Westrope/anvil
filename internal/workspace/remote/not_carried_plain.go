package remote

// Methods the contract does not carry yet. Each records itself in
// NotCarried and returns zero values, or ErrNotCarried where it can fail.

import (
	"context"

	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func (w *Workspace) PermissionGrantSession(_ string, _ string, _ string, _ config.PermissionAction) error {
	w.missing("PermissionGrantSession")
	return errNotCarried("PermissionGrantSession")
}

func (w *Workspace) PermissionGrantForever(_ string, _ string, _ config.PermissionAction, _ config.Scope) error {
	w.missing("PermissionGrantForever")
	return errNotCarried("PermissionGrantForever")
}

func (w *Workspace) MCPRefreshPrompts(_ context.Context, _ string) {
	w.missing("MCPRefreshPrompts")
}

func (w *Workspace) MCPRefreshResources(_ context.Context, _ string) {
	w.missing("MCPRefreshResources")
}

func (w *Workspace) RefreshMCPTools(_ context.Context, _ string) {
	w.missing("RefreshMCPTools")
}

func (w *Workspace) MCPRoutes() ([]agenttools.MCPRouteInfo, bool) {
	w.missing("MCPRoutes")
	return nil, false
}

func (w *Workspace) ReadMCPResource(_ context.Context, _ string, _ string) ([]workspace.MCPResourceContents, error) {
	w.missing("ReadMCPResource")
	return nil, errNotCarried("ReadMCPResource")
}

func (w *Workspace) GetMCPPrompt(_ string, _ string, _ map[string]string) (string, error) {
	w.missing("GetMCPPrompt")
	return "", errNotCarried("GetMCPPrompt")
}

func (w *Workspace) EnableDockerMCP(_ context.Context) error {
	w.missing("EnableDockerMCP")
	return errNotCarried("EnableDockerMCP")
}

func (w *Workspace) DisableDockerMCP() error {
	w.missing("DisableDockerMCP")
	return errNotCarried("DisableDockerMCP")
}

func (w *Workspace) EnableMCP(_ context.Context, _ string) error {
	w.missing("EnableMCP")
	return errNotCarried("EnableMCP")
}

func (w *Workspace) DisableMCP(_ string) error {
	w.missing("DisableMCP")
	return errNotCarried("DisableMCP")
}

func (w *Workspace) MCPAuthenticate(_ context.Context, _ string, _ func(string) error, _ func(mcpauth.Stage, string)) error {
	w.missing("MCPAuthenticate")
	return errNotCarried("MCPAuthenticate")
}
