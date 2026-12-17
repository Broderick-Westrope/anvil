package model

import (
	"errors"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestLSPSectionShowsTheWorkspacesServers(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.ws.lsp = map[string]workspace.LSPClientInfo{
		"gopls":   {Name: "gopls", State: lsp.StateStarting},
		"pyright": {Name: "pyright", State: lsp.StateError, Error: errors.New("boom")},
	}

	got := ansi.Strip(f.u.lspInfo(60, 10, false))

	require.Contains(t, got, "gopls")
	require.Contains(t, got, "starting...")
	require.Contains(t, got, "pyright")
	require.Contains(t, got, "error: boom")
	require.NotContains(t, got, "None")
}

// An LSP event, from this process or the attached server, re-reads the
// servers from the workspace, so the sidebar makes room for a new one.
func TestLSPEventRereadsTheWorkspacesServers(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.ws.lsp = map[string]workspace.LSPClientInfo{"gopls": {Name: "gopls", State: lsp.StateReady}}

	f.u.Update(pubsub.Event[app.LSPEvent]{Type: pubsub.UpdatedEvent, Payload: app.LSPEvent{Name: "gopls"}})

	require.Equal(t, f.ws.lsp, f.u.lspStates)
}
