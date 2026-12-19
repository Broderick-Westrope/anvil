package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

func (w *Workspace) mcpRefresh(ctx context.Context, name, what string) {
	ctx, cancel := withDefaultDeadline(ctx, w.deadlines.mcpConnect)
	defer cancel()
	if err := w.call(ctx, "mcp.refresh", map[string]any{"name": name, "what": what}, nil); err != nil {
		slog.Warn("Failed to refresh an attached MCP server", "name", name, "what", what, "error", err)
	}
}

func (w *Workspace) MCPRefreshPrompts(ctx context.Context, name string) {
	w.mcpRefresh(ctx, name, "prompts")
}

func (w *Workspace) MCPRefreshResources(ctx context.Context, name string) {
	w.mcpRefresh(ctx, name, "resources")
}

func (w *Workspace) RefreshMCPTools(ctx context.Context, name string) {
	w.mcpRefresh(ctx, name, "tools")
}

func (w *Workspace) MCPRoutes() ([]agenttools.MCPRouteInfo, bool) {
	var got api.MCPRoutes
	if err := w.read("mcp.routes", nil, &got); err != nil {
		slog.Warn("Failed to read the attached MCP routes", "error", err)
		return nil, false
	}
	return apiconv.FromMCPRoutes(got)
}

// MCPResources lists the server's MCP resources, or none when it can't be
// read.
func (w *Workspace) MCPResources() []workspace.MCPResource {
	var got []api.MCPResource
	if err := w.read("mcp.resource_list", nil, &got); err != nil {
		slog.Warn("Failed to read the attached MCP resources", "error", err)
		return nil
	}
	var out []workspace.MCPResource
	for _, r := range got {
		out = append(out, workspace.MCPResource{Server: r.Server, URI: r.URI, Name: r.Name, MIMEType: r.MIMEType})
	}
	return out
}

func (w *Workspace) ReadMCPResource(ctx context.Context, name, uri string) ([]workspace.MCPResourceContents, error) {
	var got []api.MCPResourceContents
	if _, err := w.c.Call(ctx, "mcp.resource_read", map[string]any{"name": name, "uri": uri}, &got); err != nil {
		return nil, err
	}
	var out []workspace.MCPResourceContents
	for _, c := range got {
		out = append(out, workspace.MCPResourceContents{URI: c.URI, MIMEType: c.MIMEType, Text: c.Text, Blob: c.Blob})
	}
	return out, nil
}

// GetMCPPrompt waits a little longer than the server's 30s bound on the
// fetch, so a slow MCP server fails with the server's error.
func (w *Workspace) GetMCPPrompt(clientID, promptID string, args map[string]string) (string, error) {
	var got struct {
		Text string `json:"text"`
	}
	params := map[string]any{"client_id": clientID, "prompt_id": promptID, "args": args}
	if err := w.callWithin(w.deadlines.write+promptMargin, "mcp.prompt_get", params, &got); err != nil {
		return "", err
	}
	return got.Text, nil
}

func (w *Workspace) mcpWrite(timeout time.Duration, method string, params any) error {
	if err := w.configWriteWithin(timeout, method, params); err != nil {
		return err
	}
	st := &w.cfg
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.rebuildErr != nil {
		return fmt.Errorf("%s: rebuild the agent's models: %w", method, st.rebuildErr)
	}
	return nil
}

func (w *Workspace) EnableDockerMCP(context.Context) error {
	return w.mcpWrite(w.deadlines.mcpConnect, "mcp.docker_set", map[string]any{"enabled": true})
}

func (w *Workspace) DisableDockerMCP() error {
	return w.mcpWrite(w.deadlines.write, "mcp.docker_set", map[string]any{"enabled": false})
}

func (w *Workspace) EnableMCP(_ context.Context, name string) error {
	return w.mcpWrite(w.deadlines.mcpConnect, "mcp.set_enabled", map[string]any{"name": name, "enabled": true})
}

func (w *Workspace) DisableMCP(name string) error {
	return w.mcpWrite(w.deadlines.write, "mcp.set_enabled", map[string]any{"name": name, "enabled": false})
}

// MCPAuthenticate runs the flow on the server, which opens the browser on
// its own host, so openURL is never called. progress gets the stages the
// server reports on a second event stream, open for the length of the call.
func (w *Workspace) MCPAuthenticate(ctx context.Context, name string, _ func(string) error, progress func(mcpauth.Stage, string)) error {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	opened := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var seen uint64
	seenCh := make(chan struct{}, 1)
	go func() {
		_ = w.c.Events(streamCtx, []string{api.ScopeProject}, "", func(ev api.Event) error {
			once.Do(func() { close(opened) })
			if ev.Type == api.EventMCPAuthProgress {
				var p api.MCPAuthProgress
				if json.Unmarshal(ev.Data, &p) == nil && p.Name == name && progress != nil {
					if stage, ok := apiconv.FromMCPAuthStage(p.Stage); ok {
						progress(stage, "")
					}
				}
			}
			_, n := splitCursor(ev.Seq)
			mu.Lock()
			seen = max(seen, n)
			mu.Unlock()
			select {
			case seenCh <- struct{}{}:
			default:
			}
			return nil
		})
		once.Do(func() { close(opened) })
	}()
	select {
	case <-opened:
	case <-time.After(readYourWritesTimeout):
	}
	seq, err := w.c.Call(ctx, "mcp.authenticate", map[string]any{"name": name}, nil)
	_, target := splitCursor(seq)
	deadline := time.After(readYourWritesTimeout)
	for {
		mu.Lock()
		done := seen >= target
		mu.Unlock()
		if done {
			return err
		}
		select {
		case <-seenCh:
		case <-deadline:
			return err
		}
	}
}
