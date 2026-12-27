package apiserver_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func TestAttachedTUIWritesAreRefusedToAgents(t *testing.T) {
	h := start(t, true)
	c := h.client("agent")
	human := []string{
		"session.rename", "session.pin", "session.delete", "session.move_leaf", "message.write_metadata",
		"subagent.steer", "subagent.cancel", "subagent.steer_remove", "subagent.steer_take_back",
		"session.regenerate_title", "session.compact", "session.carry_results",
		"branch_summary.start", "branch_summary.cancel", "branch_summary.discard",
		"filetracker.record_read", "lsp.start",
		"mcp.refresh", "mcp.docker_set", "mcp.set_enabled", "mcp.authenticate", "mcp.resource_read", "mcp.prompt_get",
	}
	for _, method := range human {
		t.Run(method, func(t *testing.T) {
			_, err := c.Call(t.Context(), method, map[string]any{}, nil)

			requireReason(t, err, api.ReasonForbidden)
		})
	}
}

func TestAttachedTUIReadsAreOpenToAgents(t *testing.T) {
	h := start(t, true)
	c := h.client("agent")
	sess, err := h.f.Sessions.Create(h.f.Context, "read", "/work")
	require.NoError(t, err)
	msg := appendMessage(t, h, sess.ID, message.User, message.TextContent{Text: "x"})
	reads := map[string]map[string]any{
		"message.list_user":           {"session_id": "none"},
		"message.branch_path":         {"leaf_id": "none"},
		"message.get":                 {"id": msg.ID},
		"message.tree":                {"session_id": "none"},
		"branch_summary.agents":       {},
		"branch_summary.worth":        {"from_leaf_id": "none"},
		"permission.unresolved_count": {},
		"filetracker.last_read":       {"session_id": "none", "path": "/x"},
		"filetracker.list":            {"session_id": "none"},
		"project.init_prompt":         {},
		"mcp.routes":                  {},
		"mcp.resource_list":           {},
	}
	for method, params := range reads {
		t.Run(method, func(t *testing.T) {
			_, err := c.Call(t.Context(), method, params, nil)

			require.NoError(t, err)
		})
	}
}
