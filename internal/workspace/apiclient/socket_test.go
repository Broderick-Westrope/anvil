package apiclient_test

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
)

// infoServer answers /v1/info with epoch on a new Unix socket, keeping
// connections alive as a host does.
func infoServer(t *testing.T, epoch string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "apiclient")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.Info{Epoch: epoch})
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return socket
}

func TestAClientPointedAtANewSocketStopsUsingTheOld(t *testing.T) {
	t.Parallel()
	c := apiclient.New(infoServer(t, "old"), "tui")
	info, err := c.Info(t.Context())
	require.NoError(t, err)
	require.Equal(t, "old", info.Epoch)

	c.SetSocket(infoServer(t, "new"))

	info, err = c.Info(t.Context())
	require.NoError(t, err)
	require.Equal(t, "new", info.Epoch)
}
