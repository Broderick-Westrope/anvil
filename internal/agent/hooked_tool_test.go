package agent

import (
	"context"
	"testing"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/stretchr/testify/require"
)

// fakeTool records the context it was invoked with so tests can assert on
// values stamped onto it by the hookedTool decorator.
type fakeTool struct {
	name   string
	called bool
	gotCtx context.Context
	resp   fantasy.ToolResponse
}

func (f *fakeTool) Info() fantasy.ToolInfo {
	return fantasy.ToolInfo{Name: f.name}
}

func (f *fakeTool) Run(ctx context.Context, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
	f.called = true
	f.gotCtx = ctx
	return f.resp, nil
}

func (f *fakeTool) ProviderOptions() fantasy.ProviderOptions     { return nil }
func (f *fakeTool) SetProviderOptions(_ fantasy.ProviderOptions) {}

// newRunner builds a hooks.Runner from a single HookConfig, running the
// config-loader path that compiles the matcher regex.
func newRunner(t *testing.T, cmd string) *hooks.Runner {
	t.Helper()
	cfg := &config.Config{
		Hooks: map[string][]config.HookConfig{
			hooks.EventPreToolUse: {{Command: cmd}},
		},
	}
	require.NoError(t, cfg.ValidateHooks())
	return hooks.NewRunner(cfg.Hooks[hooks.EventPreToolUse], t.TempDir(), t.TempDir())
}

func TestHookedTool_AllowStampsHookApproval(t *testing.T) {
	t.Parallel()

	inner := &fakeTool{name: "view", resp: fantasy.NewTextResponse("ok")}
	runner := newRunner(t, `echo '{"decision":"allow"}'`)
	tool := newHookedTool(inner, runner)

	_, err := tool.Run(t.Context(), fantasy.ToolCall{ID: "call-1", Name: "view"})
	require.NoError(t, err)
	require.True(t, inner.called, "inner tool should have run")

	// The inner tool's permission service can now treat call-1 as pre-approved.
	svc := permission.NewPermissionService(t.TempDir(), config.YoloOff, nil, nil)
	granted, err := svc.Request(inner.gotCtx, permission.CreatePermissionRequest{
		SessionID:  "s1",
		ToolCallID: "call-1",
		ToolName:   "view",
		Action:     "read",
		Path:       t.TempDir(),
	})
	require.NoError(t, err)
	require.True(t, granted.Granted, "hook allow should bypass the permission prompt")
}

func TestHookedTool_SilentDoesNotStampApproval(t *testing.T) {
	t.Parallel()

	inner := &fakeTool{name: "view", resp: fantasy.NewTextResponse("ok")}
	runner := newRunner(t, `exit 0`) // no stdout, no decision
	tool := newHookedTool(inner, runner)

	_, err := tool.Run(t.Context(), fantasy.ToolCall{ID: "call-2", Name: "view"})
	require.NoError(t, err)
	require.True(t, inner.called)

	// With no hook opinion, a fresh permission request has nothing stamped
	// and must fall through to the normal flow. We verify by checking that
	// the context does not look pre-approved for this call ID: sending a
	// request that no subscriber resolves will block until cancelled.
	svc := permission.NewPermissionService(t.TempDir(), config.YoloOff, nil, nil)
	ctx, cancel := context.WithCancel(inner.gotCtx)
	cancel()
	granted, err := svc.Request(ctx, permission.CreatePermissionRequest{
		SessionID:  "s1",
		ToolCallID: "call-2",
		ToolName:   "view",
		Action:     "read",
		Path:       t.TempDir(),
	})
	require.Error(t, err, "no approval stamped => request should reach the prompt path")
	require.False(t, granted.Granted)
}

func TestHookedTool_DenySkipsInnerTool(t *testing.T) {
	t.Parallel()

	inner := &fakeTool{name: "bash"}
	runner := newRunner(t, `echo "blocked" >&2; exit 2`)
	tool := newHookedTool(inner, runner)

	resp, err := tool.Run(t.Context(), fantasy.ToolCall{ID: "call-3", Name: "bash"})
	require.NoError(t, err)
	require.False(t, inner.called, "denied call must not reach the inner tool")
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "blocked")
}

func TestWrapToolsWithHooks(t *testing.T) {
	t.Parallel()

	runner := newRunner(t, `exit 0`)
	inputs := []fantasy.AgentTool{&fakeTool{name: "a"}, &fakeTool{name: "b"}}

	t.Run("runner wraps every tool", func(t *testing.T) {
		t.Parallel()
		out := wrapToolsWithHooks(inputs, runner)
		require.Len(t, out, len(inputs))
		for i, tool := range out {
			_, ok := tool.(*hookedTool)
			require.Truef(t, ok, "tool %d should be a *hookedTool", i)
		}
	})

	t.Run("nil runner skips the wrap", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, inputs, wrapToolsWithHooks(inputs, nil))
	})
}

func TestNewPreToolUseRunner(t *testing.T) {
	t.Parallel()

	allHooks := []config.HookConfig{
		{Command: `echo '{"context":"top-only"}'`},
		{Command: `echo '{"context":"opted-in"}'`, Subagents: true},
	}
	tests := map[string]struct {
		hooks       []config.HookConfig
		isSubAgent  bool
		wantWrapped bool
		wantContext string
	}{
		"top-level agent runs every hook": {
			hooks:       allHooks,
			wantWrapped: true,
			wantContext: "top-only\nopted-in",
		},
		"sub-agent runs only opted-in hooks": {
			hooks:       allHooks,
			isSubAgent:  true,
			wantWrapped: true,
			wantContext: "opted-in",
		},
		"sub-agent without opted-in hooks is unwrapped": {
			hooks:      allHooks[:1],
			isSubAgent: true,
		},
		"no hooks configured is unwrapped": {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			inner := &fakeTool{name: "view", resp: fantasy.NewTextResponse("ok")}
			runner := newPreToolUseRunner(tc.hooks, t.TempDir(), tc.isSubAgent)
			out := wrapToolsWithHooks([]fantasy.AgentTool{inner}, runner)
			if !tc.wantWrapped {
				require.Nil(t, runner)
				require.Same(t, fantasy.AgentTool(inner), out[0])
				return
			}

			resp, err := out[0].Run(t.Context(), fantasy.ToolCall{ID: "call-1", Name: "view"})
			require.NoError(t, err)
			require.Equal(t, "ok\n"+tc.wantContext, resp.Content)
		})
	}
}

func TestHookedTool_PassesSessionIDsToHook(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		rootSessionID string
		want          string
	}{
		"sub-agent call reports its own session and the root": {
			rootSessionID: "root",
			want:          "child root",
		},
		"missing root falls back to the session": {
			want: "child child",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			inner := &fakeTool{name: "view", resp: fantasy.NewTextResponse("ok")}
			runner := newRunner(t, `printf '{"context":"%s %s"}' "$ANVIL_SESSION_ID" "$ANVIL_ROOT_SESSION_ID"`)
			tool := newHookedTool(inner, runner)

			ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, "child")
			if tc.rootSessionID != "" {
				ctx = context.WithValue(ctx, tools.RootSessionIDContextKey, tc.rootSessionID)
			}
			resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "call-1", Name: "view"})
			require.NoError(t, err)
			require.Equal(t, "ok\n"+tc.want, resp.Content)
		})
	}
}
