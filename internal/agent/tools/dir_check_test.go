package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestFileToolsRefuseToRecreateAGoneWorkingDirectory(t *testing.T) {
	t.Parallel()
	gone := WithDirCheck(func() error { return errors.New("/repo/wt: the directory was removed or replaced") })
	tests := map[string]struct {
		tool  func(workingDir string) fantasy.AgentTool
		input func(path string) any
	}{
		"write": {
			tool: func(dir string) fantasy.AgentTool {
				return NewWriteTool(nil, &mockPermissionService{}, newMockFileTracker(), dir, gone)
			},
			input: func(path string) any { return WriteParams{FilePath: path, Content: "x"} },
		},
		"edit": {
			tool: func(dir string) fantasy.AgentTool {
				return NewEditTool(nil, &mockPermissionService{}, newMockFileTracker(), dir, gone)
			},
			input: func(path string) any { return EditParams{FilePath: path, NewString: "x"} },
		},
		"multiedit": {
			tool: func(dir string) fantasy.AgentTool {
				return NewMultiEditTool(nil, &mockPermissionService{}, newMockFileTracker(), dir, gone)
			},
			input: func(path string) any {
				return MultiEditParams{FilePath: path, Edits: []MultiEditOperation{{NewString: "x"}}}
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workingDir := filepath.Join(t.TempDir(), "wt")
			path := filepath.Join(workingDir, "src", "new.go")
			raw, err := json.Marshal(tc.input(path))
			require.NoError(t, err)
			ctx := context.WithValue(t.Context(), SessionIDContextKey, "test-session")

			resp, err := tc.tool(workingDir).Run(ctx, fantasy.ToolCall{ID: "c1", Name: name, Input: string(raw)})

			require.NoError(t, err)
			require.True(t, resp.IsError)
			require.Contains(t, resp.Content, "removed or replaced")
			_, err = os.Stat(workingDir)
			require.ErrorIs(t, err, os.ErrNotExist, "the gone directory isn't made again")
		})
	}
}
