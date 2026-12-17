package apiserver_test

import (
	"context"
	"encoding/json"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

func requireReason(t *testing.T, err error, reason string) {
	t.Helper()
	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, reason, wire.Reason, wire.Message)
}

func branchfixtureText(text string) branchfixture.Response {
	return branchfixture.Response{Text: text, InputTokens: 10}
}

func turnID(t *testing.T, ev api.Event) string {
	t.Helper()
	var fin api.TurnFinished
	require.NoError(t, json.Unmarshal(ev.Data, &fin))
	return fin.TurnID
}

func branchfixtureHeld(text string, release <-chan struct{}) branchfixture.Response {
	return branchfixture.Response{Text: text, InputTokens: 10, Release: release}
}

func attachLive(t *testing.T, h *harness) *remote.Workspace {
	t.Helper()
	w := attach(t, h)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go w.Subscribe(tea.NewProgram(nil, tea.WithContext(ctx)))
	return w
}

func serve(t *testing.T, f *branchfixture.Fixture) *harness {
	t.Helper()
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	l, err := s.Listen(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return &harness{f: f, s: s, socket: l.Endpoint.Socket}
}
