package branchfixture

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	toolsmcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/filetracker"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/dbtest"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

type Request struct {
	Body          string
	Authorization string
}

type Response struct {
	RefreshToken string
	Status       int
	Text         string
	InputTokens  int
	ToolName     string
	ToolInput    string
	// Tools, when set, makes several tool calls in one reply instead of
	// ToolName's one, with IDs tool_local, tool_local_2 and so on.
	Tools   []ToolUse
	Started chan<- struct{}
	Release      <-chan struct{}
	// Chunks, when set, streams the reply text as these deltas, flushed
	// ChunkDelay apart, instead of Text in one delta.
	Chunks     []string
	ChunkDelay time.Duration
}

// ToolUse is one tool call of a reply.
type ToolUse struct {
	Name  string
	Input string
}

type Provider struct {
	tokenPath string
	mu        sync.Mutex
	responses []Response
	requests  []Request
	stopped   chan struct{}
}

func (p *Provider) Enqueue(responses ...Response) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.responses = append(p.responses, responses...)
}

func (p *Provider) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Request(nil), p.requests...)
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		http.Error(w, "unexpected provider request", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	p.requests = append(p.requests, Request{Body: string(body), Authorization: r.Header.Get("Authorization")})
	response := Response{Text: "Local response", InputTokens: 10}
	if len(p.responses) > 0 {
		response = p.responses[0]
		p.responses = p.responses[1:]
	}
	p.mu.Unlock()
	if response.Started != nil {
		close(response.Started)
	}
	if response.Release != nil {
		select {
		case <-response.Release:
		case <-r.Context().Done():
			return
		case <-p.stopped:
			return
		}
	}
	if response.RefreshToken != "" {
		data, _ := json.Marshal(map[string]any{"providers": map[string]any{"anthropic": map[string]any{"oauth": map[string]any{"access_token": response.RefreshToken, "refresh_token": response.RefreshToken + "-refresh", "expires_in": 3600, "expires_at": 9999999999}}}})
		if err := os.WriteFile(p.tokenPath, data, 0o600); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if response.Status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.Status)
		fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"scripted provider failure"}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(name string, data any) {
		encoded, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
	}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_local", "type": "message", "role": "assistant", "model": "claude-local", "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": response.InputTokens, "output_tokens": 0}}})
	stop := "end_turn"
	toolUses := response.Tools
	if response.ToolName != "" {
		toolUses = []ToolUse{{Name: response.ToolName, Input: response.ToolInput}}
	}
	if len(toolUses) > 0 {
		stop = "tool_use"
		for i, use := range toolUses {
			id := "tool_local"
			if i > 0 {
				id = fmt.Sprintf("tool_local_%d", i+1)
			}
			if i > 0 {
				event("content_block_stop", map[string]any{"type": "content_block_stop", "index": i - 1})
			}
			event("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "tool_use", "id": id, "name": use.Name, "input": map[string]any{}}})
			event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": use.Input}})
		}
	} else {
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		chunks := response.Chunks
		if len(chunks) == 0 {
			chunks = []string{response.Text}
		}
		for _, chunk := range chunks {
			event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": chunk}})
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(response.ChunkDelay)
		}
	}
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": max(len(toolUses)-1, 0)})
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 5}})
	event("message_stop", map[string]any{"type": "message_stop"})
}

type Fixture struct {
	Conn        *sql.DB
	Queries     *db.Queries
	Messages    message.Service
	Sessions    session.Service
	Coordinator agent.Coordinator
	Workspace   *workspace.AppWorkspace
	Config      *config.ConfigStore
	Provider    *Provider
	Permissions permission.Service
	Context     context.Context
}

func (f *Fixture) WaitBackgroundJobs() {
	f.Coordinator.(interface{ WaitBackgroundJobs() }).WaitBackgroundJobs()
}

// Option configures a fixture.
type Option func(*options)

type options struct {
	agents    []string
	delegates map[string][]string
	tools     []string
	hooks     []config.HookConfig
	mcps      config.MCPs
	runner    jobstore.Runner
	claims    bool
	restarts  *jobstore.Runner
	coord     []agent.CoordinatorOption
}

// WithCoordinatorOptions builds the coordinator with opts too.
func WithCoordinatorOptions(opts ...agent.CoordinatorOption) Option {
	return func(o *options) { o.coord = append(o.coord, opts...) }
}

// WithMCP configures MCP servers before the coordinator is built, as if
// they were in anvil.json at startup: enabled non-lazy servers are
// connected, lazy ones are left deferred. MCP state is global, so tests
// using it must not run in parallel and should give each server its own
// name.
func WithMCP(mcps config.MCPs) Option {
	return func(o *options) { o.mcps = mcps }
}

// WithAgents adds specialist agents, defined in a plugin, that can use
// view, grep and bash.
func WithAgents(names ...string) Option {
	return func(o *options) { o.agents = append(o.agents, names...) }
}

// WithAgentDelegating adds a specialist agent, like WithAgents, that may
// also delegate to delegates with task.
func WithAgentDelegating(name string, delegates ...string) Option {
	return func(o *options) {
		o.agents = append(o.agents, name)
		if o.delegates == nil {
			o.delegates = map[string][]string{}
		}
		o.delegates[name] = delegates
	}
}

// WithOrchestratorTools gives the orchestrator tools besides todos.
func WithOrchestratorTools(names ...string) Option {
	return func(o *options) { o.tools = append(o.tools, names...) }
}

// WithPreToolUseHook adds a PreToolUse hook.
func WithPreToolUseHook(hook config.HookConfig) Option {
	return func(o *options) { o.hooks = append(o.hooks, hook) }
}

// WithRunnerClaims has the coordinator claim the sessions it runs as the
// process self.
func WithRunnerClaims(self jobstore.Runner) Option {
	return func(o *options) {
		o.runner = self
		o.claims = true
	}
}

// WithRestarts has the coordinator keep what a restart carries in the
// fixture's database, as the process self.
func WithRestarts(self jobstore.Runner) Option {
	return func(o *options) { o.restarts = &self }
}

func New(t *testing.T, opts ...Option) *Fixture {
	t.Helper()
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	originalTransport := http.DefaultTransport
	transport := originalTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return nil, fmt.Errorf("fixture blocks non-local HTTP host %q", host)
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	http.DefaultTransport = transport
	t.Cleanup(transport.CloseIdleConnections)
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "ANVIL_GLOBAL_CONFIG", "ANVIL_GLOBAL_DATA"} {
		t.Setenv(key, t.TempDir())
	}
	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(key, "")
	}
	t.Setenv("ANVIL_DISABLE_PROVIDER_AUTO_UPDATE", "1")
	t.Setenv("DO_NOT_TRACK", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	workingDir := t.TempDir()
	orchestratorTools, err := json.Marshal(append([]string{"todos"}, o.tools...))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "anvil.json"), []byte(`{"agents":{"orchestrator":{"tools":`+string(orchestratorTools)+`}}}`), 0o600))
	cfg, err := config.Init(workingDir, t.TempDir(), false)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(config.GlobalConfigData(), []byte(`{"providers":{"anthropic":{"oauth":{"access_token":"fresh-token","refresh_token":"fresh-refresh","expires_in":3600,"expires_at":9999999999}}}}`), 0o600))
	provider := &Provider{stopped: make(chan struct{}), tokenPath: config.GlobalConfigData()}
	server := httptest.NewServer(provider)
	t.Cleanup(server.Close)
	cfg.Config().Providers = csync.NewMap[string, config.ProviderConfig]()
	cfg.Config().Providers.Set("anthropic", config.ProviderConfig{ID: "anthropic", Type: catwalk.TypeAnthropic, BaseURL: server.URL, APIKey: "local-key", Models: []catwalk.Model{{ID: "claude-local", ContextWindow: 200000, DefaultMaxTokens: 1024, SupportsImages: true}}})
	cfg.Config().Models = map[config.SelectedModelType]config.SelectedModel{
		config.SelectedModelTypeLarge: {Provider: "anthropic", Model: "claude-local"},
		config.SelectedModelTypeSmall: {Provider: "anthropic", Model: "claude-local"},
	}
	no := false
	cfg.Config().Options.AutoLSP = &no
	cfg.Config().Options.DisableAutoSummarize = false
	cfg.Config().Options.ContextPaths = nil
	cfg.Config().Options.SkillsPaths = nil
	cfg.Config().LSP = nil
	cfg.Config().MCP = nil
	cfg.Config().Plugins = nil
	if len(o.hooks) > 0 {
		cfg.Config().Hooks = map[string][]config.HookConfig{"PreToolUse": o.hooks}
	}
	connectMCPs(t, ctx, cfg, o.mcps)
	if len(o.agents) > 0 {
		pluginDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(pluginDir, "agents"), 0o755))
		for _, name := range o.agents {
			delegates, taskTool := "[]", ""
			if d := o.delegates[name]; len(d) > 0 {
				delegates, taskTool = "["+strings.Join(d, ", ")+"]", "\n  - task"
			}
			md := "---\nrole: Test " + name + "\ndelegates_to: " + delegates + "\ntools:\n  - view\n  - grep\n  - bash" + taskTool + "\n---\nYou are " + name + ".\n"
			require.NoError(t, os.WriteFile(filepath.Join(pluginDir, "agents", name+".md"), []byte(md), 0o644))
		}
		cfg.Config().Plugins = []config.PluginConfig{{Path: pluginDir}}
	}
	conn, err := db.Connect(ctx, dbtest.DataDir(t))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	queries := db.New(conn)
	messages := message.NewService(queries, message.WithConn(conn))
	sessions := session.NewService(queries, conn)
	permissions := permission.NewPermissionService(cfg.WorkingDir(), config.YoloOff, nil, cfg, permission.WithSessionRoots(app.SessionRoots(sessions)))
	tracker := filetracker.NewService(queries)
	manager := lsp.NewManager(cfg)
	var coordOpts []agent.CoordinatorOption
	if o.claims {
		coordOpts = append(coordOpts, agent.WithRunnerClaims(jobstore.NewSessionRunners(queries, o.runner)))
	}
	if o.restarts != nil {
		coordOpts = append(coordOpts, agent.WithRestarts(restart.NewStore(queries), *o.restarts))
	}
	coordOpts = append(coordOpts, o.coord...)
	coord, err := agent.NewCoordinator(ctx, cfg, sessions, messages, permissions, tracker, manager, nil, nil, nil, nil, nil, nil, coordOpts...)
	require.NoError(t, err)
	w := workspace.NewAppWorkspace(&app.App{Sessions: sessions, Messages: messages, Permissions: permissions, FileTracker: tracker, Queries: queries, LSPManager: manager, AgentCoordinator: coord}, cfg)
	t.Cleanup(func() {
		cancel()
		close(provider.stopped)
		coord.CancelAll()
		coord.(interface{ WaitBackgroundJobs() }).WaitBackgroundJobs()
		require.NoError(t, messages.FlushAll(context.Background()))
	})
	return &Fixture{Conn: conn, Queries: queries, Messages: messages, Sessions: sessions, Coordinator: coord, Workspace: w, Config: cfg, Provider: provider, Permissions: permissions, Context: ctx}
}

func connectMCPs(t *testing.T, ctx context.Context, cfg *config.ConfigStore, mcps config.MCPs) {
	t.Helper()
	cfg.Config().MCP = mcps
	for _, name := range slices.Sorted(maps.Keys(mcps)) {
		t.Cleanup(func() {
			_ = toolsmcp.DisableSingle(cfg, name)
			toolsmcp.DeleteStateForTest(name)
			toolsmcp.DeleteToolsForTest(name)
		})
		switch m := mcps[name]; {
		case m.Disabled:
			toolsmcp.SetStateForTest(name, toolsmcp.StateDisabled)
		case m.IsLazy():
			toolsmcp.SetStateForTest(name, toolsmcp.StateDeferred)
		default:
			// A server that fails to connect is left in error, as at
			// startup; tests can assert on that.
			_ = toolsmcp.InitializeSingle(ctx, name, cfg, nil)
		}
	}
}
