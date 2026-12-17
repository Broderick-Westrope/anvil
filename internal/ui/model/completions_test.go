package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/completions"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

// Typing @ offers the workspace's MCP resources, so an attached window
// offers the server's.
func TestAtOffersTheWorkspacesMCPResources(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.ws.resources = []workspace.MCPResource{{Server: "notes", URI: "notes://today", Name: "today"}}
	f.u.focus = uiFocusEditor

	_, cmd := f.u.Update(tea.KeyPressMsg{Code: '@', Text: "@"})

	var loaded []completions.ResourceCompletionValue
	for _, msg := range cmdMsgs(cmd) {
		if m, ok := msg.(completions.CompletionItemsLoadedMsg); ok {
			loaded = m.Resources
		}
	}
	require.Equal(t, []completions.ResourceCompletionValue{{MCPName: "notes", URI: "notes://today", Title: "today"}}, loaded)
}
