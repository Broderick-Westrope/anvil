package remote

import (
	"encoding/json"
	"testing"

	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

func TestANoteEditPromptDecodesAsAnEdit(t *testing.T) {
	t.Parallel()
	want := agenttools.EditPermissionsParams{FilePath: "/notes/a.md", OldContent: "a\n", NewContent: "a\nb\n"}
	raw, err := json.Marshal(want)
	require.NoError(t, err)

	got := fromPermissionRequest(api.PermissionRequest{ToolName: agenttools.NoteEditToolName, Params: raw})

	require.Equal(t, want, got.Params)
}
