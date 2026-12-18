package remote_test

import (
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/stretchr/testify/require"

	mcptools "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

// An lsp.changed reaches the TUI as the LSP event the serving process's
// TUI gets, so the attached sidebar redraws.
func TestLSPChangedNudgesTheTUIWithAnLSPEvent(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeProject, api.EventLSPChanged, api.LSPState{
		Name: "gopls", State: "error", Error: "crashed", Diagnostics: api.LSPDiagnostics{Errors: 1, Hints: 2},
	})
	settle(t, w)

	var got []app.LSPEvent
	for _, m := range drain(msgs) {
		// The snapshot's nudge to re-read names no server.
		if ev, ok := m.(pubsub.Event[app.LSPEvent]); ok && ev.Payload.Name != "" {
			got = append(got, ev.Payload)
		}
	}
	require.Len(t, got, 1)
	require.Equal(t, "gopls", got[0].Name)
	require.Equal(t, lsp.StateError, got[0].State)
	require.EqualError(t, got[0].Error, "crashed")
	require.Equal(t, 3, got[0].DiagnosticCount)
}

func TestCommandsComeFromTheServersCommandList(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("command.list", []api.Command{
		{Kind: api.CommandCustom, ID: "project:fix", Name: "fix", Source: "project", Problems: []string{"broken"}},
		{Kind: api.CommandMCPPrompt, ID: "srv:review", Title: "review", PromptID: "review", ClientID: "srv"},
	})
	w := attach(t, f)

	custom, err := w.CustomCommands()

	require.NoError(t, err)
	require.Equal(t, []commands.CustomCommand{{ID: "project:fix", Name: "fix", Source: "project", Problems: []string{"broken"}}}, custom)
	require.Equal(t, []commands.MCPPrompt{{ID: "srv:review", Title: "review", PromptID: "review", ClientID: "srv"}}, w.MCPPromptCommands())
}

func TestCommandsFailWhenTheServerFails(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("command.list", []api.Command{{Kind: api.CommandCustom, ID: "fix"}, {Kind: api.CommandMCPPrompt, ID: "p"}})
	f.fail("command.list", "down")
	w := attach(t, f)

	custom, err := w.CustomCommands()

	require.ErrorContains(t, err, "down")
	require.Nil(t, custom)
	require.Nil(t, w.MCPPromptCommands())
}

// The TUI reads custom commands and MCP prompts in two Cmds after one
// commands.changed; both halves come from one command.list.
func TestOneLoadOfCommandsAndPromptsMakesOneCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("command.list", []api.Command{{Kind: api.CommandCustom, ID: "fix"}, {Kind: api.CommandMCPPrompt, ID: "p"}})
	w := attach(t, f)
	stream(t, w)

	_, err := w.CustomCommands()
	require.NoError(t, err)
	w.MCPPromptCommands()
	require.Len(t, f.callsTo("command.list"), 1)

	f.publish(t, api.ScopeProject, api.EventCommandsChanged, []api.Command{})
	settle(t, w)
	w.MCPPromptCommands()
	require.Len(t, f.callsTo("command.list"), 2, "an event starts a new load")

	w.ReloadConfigAndPlugins(t.Context())
	_, err = w.CustomCommands()
	require.NoError(t, err)
	require.Len(t, f.callsTo("command.list"), 3, "a reload starts a new load")
}

func TestCommandsAreReadAgainOnceTheLoadIsOver(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("command.list", []api.Command{{Kind: api.CommandCustom, ID: "fix"}})
	w := attach(t, f)
	_, err := w.CustomCommands()
	require.NoError(t, err)

	time.Sleep(remote.CommandsShare)
	_, err = w.CustomCommands()

	require.NoError(t, err)
	require.Len(t, f.callsTo("command.list"), 2)
}

func TestAFailedCommandListIsReadAgain(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("command.list", []api.Command{{Kind: api.CommandCustom, ID: "fix"}})
	f.fail("command.list", "down")
	w := attach(t, f)
	_, err := w.CustomCommands()
	require.ErrorContains(t, err, "down")

	f.heal("command.list")
	custom, err := w.CustomCommands()

	require.NoError(t, err)
	require.Equal(t, []commands.CustomCommand{{ID: "fix"}}, custom)
}

// A commands.changed, from a plugin reload in another window, tells the
// TUI to read the commands again.
func TestCommandsChangedNudgesTheTUI(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeProject, api.EventCommandsChanged, []api.Command{})
	settle(t, w)

	var nudged int
	for _, m := range drain(msgs) {
		if _, ok := m.(pubsub.Event[workspace.CommandsChanged]); ok {
			nudged++
		}
	}
	require.Equal(t, 1, nudged)
}

func TestProviderAPIKeyIsTestedByTheServer(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		result  api.ProviderTestResult
		fail    string
		wantErr string
	}{
		"accepted":           {result: api.ProviderTestResult{OK: true}},
		"rejected":           {result: api.ProviderTestResult{Error: "401 unauthorized"}, wantErr: "401 unauthorized"},
		"server unreachable": {result: api.ProviderTestResult{OK: true}, fail: "down", wantErr: "down"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.result("provider.test", tc.result)
			if tc.fail != "" {
				f.fail("provider.test", tc.fail)
			}
			w := attach(t, f)

			err := w.TestProviderAPIKey(catwalk.Provider{ID: "openai", Name: "OpenAI"}, "sk-typed")

			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			require.Equal(t, []map[string]any{{"provider": "openai", "api_key": "sk-typed"}}, f.callsTo("provider.test"))
		})
	}
}

// An mcp.changed reaches the TUI as the MCP state event the serving
// process's TUI gets, so the attached status list redraws.
func TestMCPChangedNudgesTheTUIWithAnMCPEvent(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeProject, api.EventMCPChanged, api.MCPChanged{Name: "notes", State: "connected", Tools: 3})

	require.Eventually(t, func() bool {
		for _, m := range drain(msgs) {
			if ev, ok := m.(pubsub.Event[mcptools.Event]); ok && ev.Payload == (mcptools.Event{Type: mcptools.EventStateChanged, Name: "notes"}) {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, 3, w.MCPGetStates()["notes"].Counts.Tools)
}

// The TUI reads MCP and LSP state at start, before the stream's snapshot,
// so the snapshot tells it to read them again.
func TestASnapshotNudgesTheTUIToRereadMCPAndLSP(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	var mcpNudged, lspNudged bool
	require.Eventually(t, func() bool {
		for _, m := range drain(msgs) {
			switch m.(type) {
			case pubsub.Event[mcptools.Event]:
				mcpNudged = true
			case pubsub.Event[app.LSPEvent]:
				lspNudged = true
			}
		}
		return mcpNudged && lspNudged
	}, 5*time.Second, 10*time.Millisecond)
}

// A model chosen in the serving window arrives as config and instance
// state; the attached TUI is told to redraw so its header shows it.
func TestConfigAndInstanceChangesTellTheTUIToRedraw(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{api.EventConfigChanged, api.EventInstanceChanged} {
		t.Run(typ, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			msgs := stream(t, w)
			var data any = api.Config{}
			if typ == api.EventInstanceChanged {
				data = api.InstanceState{Ready: true, Model: &api.AgentModel{Selected: api.SelectedModel{Model: "claude-haiku-5-5", Provider: "anthropic"}}}
			}

			f.publish(t, api.ScopeGlobal, typ, data)

			require.Eventually(t, func() bool {
				for _, m := range drain(msgs) {
					if _, ok := m.(pubsub.Event[workspace.InstanceChanged]); ok {
						return true
					}
				}
				return false
			}, 5*time.Second, 10*time.Millisecond)
		})
	}
}

// Each instance.changed replaces the held instance: a field the new copy
// omits, like the last model's reasoning effort, must not survive it.
func TestAnInstanceChangeReplacesTheModelWhole(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Ready: true, Model: &api.AgentModel{
		Selected: api.SelectedModel{Model: "opus", Provider: "anthropic", ReasoningEffort: "medium"},
		Catwalk:  api.Model{ID: "opus", CanReason: true, ReasoningLevels: []string{"low", "medium", "high"}},
	}})
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Ready: true, Model: &api.AgentModel{
		Selected: api.SelectedModel{Model: "haiku", Provider: "anthropic"},
		Catwalk:  api.Model{ID: "haiku", CanReason: true},
	}})

	require.Eventually(t, func() bool { return w.AgentModel().ModelCfg.Model == "haiku" }, 5*time.Second, 10*time.Millisecond)
	got := w.AgentModel()
	require.Empty(t, got.ModelCfg.ReasoningEffort)
	require.Empty(t, got.CatwalkCfg.ReasoningLevels)
}
