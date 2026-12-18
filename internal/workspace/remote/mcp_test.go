package remote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
)

func TestMCPWritesReportTheRebuildError(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		rebuildError string
		wantErr      string
	}{
		"rebuilt":        {},
		"rebuild failed": {rebuildError: "no model", wantErr: "mcp.set_enabled: rebuild the agent's models: no model"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.result("mcp.set_enabled", api.ConfigWriteResult{RebuildError: tc.rebuildError})

			err := attach(t, f).DisableMCP("gh")

			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.wantErr)
			}
			require.Equal(t, []map[string]any{{"name": "gh", "enabled": false}}, f.callsTo("mcp.set_enabled"))
		})
	}
}

func TestAFailedMCPWriteReportsTheCallsError(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("mcp.set_enabled", api.ConfigWriteResult{RebuildError: "no model"})
	f.fail("mcp.set_enabled", "read-only")

	require.ErrorContains(t, attach(t, f).DisableMCP("gh"), "read-only")
}

func TestMCPAuthenticateReportsOnlyItsServersStagesAndWaitsForThem(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.respondAt("mcp.authenticate", "e.3", func() {
		time.Sleep(100 * time.Millisecond)
		f.publish(t, api.ScopeProject, api.EventMCPAuthProgress, api.MCPAuthProgress{Name: "other", Stage: "discovering"})
		f.publish(t, api.ScopeProject, api.EventMCPChanged, map[string]any{"name": "gh", "stage": "registering"})
		f.publish(t, api.ScopeProject, api.EventMCPAuthProgress, api.MCPAuthProgress{Name: "gh", Stage: "exchanging"})
	})
	w := attach(t, f)
	var stages []mcpauth.Stage
	started := time.Now()

	err := w.MCPAuthenticate(t.Context(), "gh", nil, func(s mcpauth.Stage, _ string) { stages = append(stages, s) })

	require.NoError(t, err)
	require.Equal(t, []mcpauth.Stage{mcpauth.StageExchanging}, stages)
	require.Less(t, time.Since(started), time.Second, "returns once its events arrive, not at the timeout")
}
