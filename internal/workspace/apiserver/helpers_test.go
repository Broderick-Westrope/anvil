package apiserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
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
	return serveFixture(t, f, func(s *apiserver.Server) { apiserver.TreatPeersAs(s, false) }, "")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogs sends the default logger's records to a buffer until the
// test ends and returns a reader of what was logged. A test using it can't
// call t.Parallel.
func captureLogs(t *testing.T) func() string {
	t.Helper()
	var logs syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return logs.String
}
