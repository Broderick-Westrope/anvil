package remote

import (
	"encoding/json"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
	"github.com/stretchr/testify/require"
)

func TestAConfirmPromptStaysConfirmAcrossTheWire(t *testing.T) {
	t.Parallel()
	wire := apiconv.PermissionRequest(permission.PermissionRequest{ID: "p", ToolName: "bash", Input: "gh pr comment 7", ConfirmRule: "bash:gh *pr comment *"})
	raw, err := json.Marshal(wire)
	require.NoError(t, err)
	var decoded api.PermissionRequest
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.NotEmpty(t, fromPermissionRequest(decoded).ConfirmRule)

	w := &Workspace{}
	w.addPending(decoded)
	require.NotEmpty(t, w.pending[0].ConfirmRule)
}
