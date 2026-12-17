package apiserver

import (
	"context"
	"fmt"

	"github.com/pkg/browser"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type (
	mcpRefreshParams struct {
		Name string `json:"name"`
		// What is tools, prompts or resources.
		What string `json:"what"`
	}
	mcpResourceParams struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}
	mcpPromptParams struct {
		ClientID string            `json:"client_id"`
		PromptID string            `json:"prompt_id"`
		Args     map[string]string `json:"args"`
	}
	mcpDockerParams struct {
		Enabled bool `json:"enabled"`
	}
	mcpEnableParams struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	mcpNameRef struct {
		Name string `json:"name"`
	}
)

func (s *Server) mcpMethods() map[string]method {
	return map[string]method{
		"mcp.refresh":       {fn: handle(s.mcpRefresh), mutates: true},
		"mcp.routes":        {fn: handle(s.mcpRoutes), agentAllowed: true},
		"mcp.resource_list": {fn: handle(s.mcpResourceList), agentAllowed: true},
		"mcp.resource_read": {fn: handle(s.mcpResourceRead), mutates: true},
		"mcp.prompt_get":    {fn: handle(s.mcpPromptGet), mutates: true},
		"mcp.docker_set":    {fn: handle(s.mcpDockerSet), mutates: true},
		"mcp.set_enabled":   {fn: handle(s.mcpSetEnabled), mutates: true},
		"mcp.authenticate":  {fn: handle(s.mcpAuthenticate), mutates: true},
	}
}

var mcpRefreshers = map[string]func(workspace.Workspace, context.Context, string){
	"tools":     workspace.Workspace.RefreshMCPTools,
	"prompts":   workspace.Workspace.MCPRefreshPrompts,
	"resources": workspace.Workspace.MCPRefreshResources,
}

func (s *Server) mcpRefresh(ctx context.Context, _ *callContext, p mcpRefreshParams) (empty, error) {
	refresh, ok := mcpRefreshers[p.What]
	if !ok {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("unknown refresh %q; want tools, prompts or resources", p.What)}
	}
	refresh(s.ws, ctx, p.Name)
	return empty{}, nil
}

func (s *Server) mcpRoutes(context.Context, *callContext, empty) (api.MCPRoutes, error) {
	return apiconv.MCPRoutes(s.ws.MCPRoutes()), nil
}

func (s *Server) mcpResourceList(context.Context, *callContext, empty) ([]api.MCPResource, error) {
	out := []api.MCPResource{}
	for _, r := range s.ws.MCPResources() {
		out = append(out, api.MCPResource{Server: r.Server, URI: r.URI, Name: r.Name, MIMEType: r.MIMEType})
	}
	return out, nil
}

func (s *Server) mcpResourceRead(ctx context.Context, _ *callContext, p mcpResourceParams) ([]api.MCPResourceContents, error) {
	contents, err := s.ws.ReadMCPResource(ctx, p.Name, p.URI)
	if err != nil {
		return nil, err
	}
	out := make([]api.MCPResourceContents, 0, len(contents))
	for _, c := range contents {
		out = append(out, api.MCPResourceContents{URI: c.URI, MIMEType: c.MIMEType, Text: c.Text, Blob: c.Blob})
	}
	return out, nil
}

func (s *Server) mcpPromptGet(_ context.Context, _ *callContext, p mcpPromptParams) (textResult, error) {
	text, err := s.ws.GetMCPPrompt(p.ClientID, p.PromptID, p.Args)
	if err != nil {
		return textResult{}, err
	}
	return textResult{Text: text}, nil
}

func (s *Server) mcpDockerSet(ctx context.Context, _ *callContext, p mcpDockerParams) (api.ConfigWriteResult, error) {
	var err error
	if p.Enabled {
		err = s.ws.EnableDockerMCP(ctx)
	} else {
		err = s.ws.DisableDockerMCP()
	}
	if err != nil {
		return api.ConfigWriteResult{}, err
	}
	return s.configWritten(ctx, true), nil
}

func (s *Server) mcpSetEnabled(ctx context.Context, _ *callContext, p mcpEnableParams) (api.ConfigWriteResult, error) {
	var err error
	if p.Enabled {
		err = s.ws.EnableMCP(ctx, p.Name)
	} else {
		err = s.ws.DisableMCP(p.Name)
	}
	if err != nil {
		return api.ConfigWriteResult{}, err
	}
	return s.configWritten(ctx, true), nil
}

func (s *Server) mcpAuthenticate(ctx context.Context, _ *callContext, p mcpNameRef) (empty, error) {
	progress := func(stage mcpauth.Stage, _ string) {
		s.rec.record(api.EventMCPAuthProgress, api.ClassState, api.ScopeProject, "mcp_auth:"+p.Name,
			api.MCPAuthProgress{Name: p.Name, Stage: apiconv.MCPAuthStage(stage)})
	}
	return empty{}, s.ws.MCPAuthenticate(ctx, p.Name, browser.OpenURL, progress)
}
