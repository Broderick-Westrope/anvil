package agent

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

// TestNewToolAccessReportsInvalidFilter pins the error buildTools only
// logs. The TestBuildTools tests cover which tools each filter allows.
func TestNewToolAccessReportsInvalidFilter(t *testing.T) {
	t.Parallel()
	_, err := newToolAccess(config.Agent{AllowedTools: []string{"view", "!bash"}}, nil)
	require.Error(t, err)
	_, err = newToolAccess(config.Agent{AllowedTools: []string{"!bash"}}, nil)
	require.NoError(t, err)
}

func TestToolAccessReachableMCPs(t *testing.T) {
	t.Parallel()
	configured := config.MCPs{
		"muninn":       {Type: config.MCPStdio, Route: config.MCPRouteDirect},
		"launchdarkly": {Type: config.MCPHttp},
		"slack":        {Type: config.MCPHttp, Disabled: true},
	}

	tests := map[string]struct {
		agent config.Agent
		opts  *config.Options
		mcps  config.MCPs
		want  map[string][]string
	}{
		"servers the agent lists but nobody configured are left out": {
			agent: config.Agent{AllowedMCP: map[string][]string{"muninn": nil, "notion": nil}},
			mcps:  configured,
			want:  map[string][]string{"muninn": nil},
		},
		"disabled servers are left out": {
			agent: config.Agent{AllowedMCP: map[string][]string{"muninn": nil, "slack": nil}},
			mcps:  configured,
			want:  map[string][]string{"muninn": nil},
		},
		"tool limits are kept": {
			agent: config.Agent{AllowedMCP: map[string][]string{"launchdarkly": {"get-flags"}}},
			mcps:  configured,
			want:  map[string][]string{"launchdarkly": {"get-flags"}},
		},
		"no reachable servers is empty": {
			agent: config.Agent{AllowedMCP: map[string][]string{"notion": nil}},
			mcps:  configured,
			want:  map[string][]string{},
		},
		"unrestricted agent reaches every enabled server": {
			mcps: configured,
			want: map[string][]string{"launchdarkly": nil, "muninn": nil},
		},
		"without call_mcp_tool only servers routed direct by config are reachable, under-reporting auto": {
			agent: config.Agent{AllowedTools: []string{"!call_mcp_tool"}},
			mcps:  configured,
			want:  map[string][]string{"muninn": nil},
		},
		"globally disabled call_mcp_tool also limits to direct servers": {
			opts: &config.Options{DisabledTools: []string{"call_mcp_tool"}},
			mcps: configured,
			want: map[string][]string{"muninn": nil},
		},
		"no configured servers is nil": {
			agent: config.Agent{AllowedMCP: map[string][]string{"muninn": nil}},
			want:  nil,
		},
		"every server disabled is nil": {
			mcps: config.MCPs{"slack": {Type: config.MCPHttp, Disabled: true}},
			want: nil,
		},
		"docker is listed direct, so it stays reachable without call_mcp_tool": {
			agent: config.Agent{AllowedTools: []string{"!call_mcp_tool"}},
			mcps:  config.MCPs{config.DockerMCPName: {Type: config.MCPStdio}},
			want:  map[string][]string{config.DockerMCPName: nil},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			access, err := newToolAccess(tc.agent, tc.opts)
			require.NoError(t, err)
			require.Equal(t, tc.want, access.reachableMCPs(tc.mcps))
		})
	}
}
