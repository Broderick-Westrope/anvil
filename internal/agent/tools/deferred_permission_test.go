package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

// TestADeferredPromptPassesUpFromEveryPermissionCallSite runs each tool
// that asks permission while a restart defers prompts, and checks the tool
// returns permission.ErrDeferred, so the call is deferred rather than
// answered.
func TestADeferredPromptPassesUpFromEveryPermissionCallSite(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		// setup returns the tool and its input.
		setup func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any)
	}{
		"write": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			return NewWriteTool(nil, perms, newMockFileTracker(), workingDir), WriteParams{FilePath: "new.txt", Content: "hi\n"}
		}},
		"write gate read outside the working directory": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			path := filepath.Join(t.TempDir(), "unread.txt")
			require.NoError(t, os.WriteFile(path, []byte("old\n"), 0o644))
			return NewWriteTool(nil, perms, newMockFileTracker(), workingDir), WriteParams{FilePath: path, Content: "new\n"}
		}},
		"edit create": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			return NewEditTool(nil, perms, newMockFileTracker(), workingDir), EditParams{FilePath: "new.txt", NewString: "hi\n"}
		}},
		"edit delete": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			tracker := readFile(t, workingDir, "a.txt", "keep\ndrop\n")
			return NewEditTool(nil, perms, tracker, workingDir), EditParams{FilePath: "a.txt", OldString: "drop\n"}
		}},
		"edit replace": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			tracker := readFile(t, workingDir, "a.txt", "old\n")
			return NewEditTool(nil, perms, tracker, workingDir), EditParams{FilePath: "a.txt", OldString: "old", NewString: "new"}
		}},
		"multiedit create": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			return NewMultiEditTool(nil, perms, newMockFileTracker(), workingDir), MultiEditParams{FilePath: "new.txt", Edits: []MultiEditOperation{{NewString: "hi\n"}}}
		}},
		"multiedit existing": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			tracker := readFile(t, workingDir, "a.txt", "old\n")
			return NewMultiEditTool(nil, perms, tracker, workingDir), MultiEditParams{FilePath: "a.txt", Edits: []MultiEditOperation{{OldString: "old", NewString: "new"}}}
		}},
		"ls outside the working directory": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			return NewLsTool(perms, workingDir, config.ToolLs{}), LSParams{Path: t.TempDir()}
		}},
		"view outside the working directory": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			path := filepath.Join(t.TempDir(), "outside.txt")
			require.NoError(t, os.WriteFile(path, []byte("hi\n"), 0o644))
			return NewViewTool(nil, perms, mockFileTracker{}, nil, nil, nil, workingDir), ViewParams{FilePath: path}
		}},
		"bash": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			return NewBashTool(perms, workingDir, t.TempDir(), nil, nil), BashParams{Command: "touch made.txt"}
		}},
		"fetch": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			server := newFetchServer(t, serveBody("text/plain", "abc"))
			return NewFetchTool(perms, workingDir, server.Client()), FetchParams{URL: server.URL, Format: "text"}
		}},
		"download": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			server := newFetchServer(t, serveBody("text/plain", "abc"))
			return NewDownloadTool(perms, workingDir, server.Client()), DownloadParams{URL: server.URL, FilePath: "out.txt"}
		}},
		"lsp_rename": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			path := writeFakeLangFile(t, workingDir, "a.fakelang", renameTestSource)
			manager := newFakeLSP(t, workingDir, map[string]fakeLSPReply{"textDocument/rename": {Result: fooToBarEdit(path)}})
			return NewRenameTool(manager, perms, nil, workingDir), RenameParams{Symbol: "Foo", NewName: "Bar"}
		}},
		"list_mcp_resources": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			return NewListMCPResourcesTool(config.NewTestStore(&config.Config{}), perms), ListMCPResourcesParams{MCPName: "srv"}
		}},
		"read_mcp_resource": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			return NewReadMCPResourceTool(config.NewTestStore(&config.Config{}), perms), ReadMCPResourceParams{MCPName: "srv", URI: "file:///a"}
		}},
		"mcp tool": {setup: func(t *testing.T, perms permission.Service, workingDir string) (fantasy.AgentTool, any) {
			tool := &Tool{mcpName: "srv", permissions: perms, workingDir: workingDir, tool: &mcp.RegisteredTool{Tool: &mcp.Tool{
				Name: "do_it", InputSchema: objectSchema(nil, map[string]any{}),
			}}}
			return tool, map[string]any{}
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workingDir := t.TempDir()
			perms := permission.NewPermissionService(workingDir, config.YoloOff, nil, nil)
			perms.(permission.Deferrer).DeferPrompts()
			tool, params := tc.setup(t, perms, workingDir)
			input, err := json.Marshal(params)
			require.NoError(t, err)

			_, err = tool.Run(sessionCtx(), fantasy.ToolCall{ID: "call-1", Name: tool.Info().Name, Input: string(input)})

			require.ErrorIs(t, err, permission.ErrDeferred)
		})
	}
}

// readFile writes content to name in dir and returns a tracker that has
// seen it read.
func readFile(t *testing.T, dir, name, content string) *mockFileTrackerService {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	tracker := newMockFileTracker()
	tracker.RecordRead(t.Context(), "test-session", path)
	return tracker
}
