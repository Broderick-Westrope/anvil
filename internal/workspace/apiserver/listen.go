package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// maxSocketPath is the longest Unix socket path every supported OS accepts
// (macOS's sun_path holds 104 bytes including the terminator).
const maxSocketPath = 103

// Listening is a server bound to its socket.
type Listening struct {
	Endpoint api.Endpoint
	srv      *http.Server
	runFile  string
}

// RunDir is where listening instances put their run files.
func RunDir(dataDir string) string { return filepath.Join(dataDir, "run") }

// Listen binds the server to a socket only the current user can reach and
// writes its run file. Windows isn't served yet.
func (s *Server) Listen(dataDir string) (*Listening, error) {
	if runtime.GOOS == "windows" {
		return nil, errors.New("anvil serve isn't available on Windows yet")
	}
	dir := RunDir(dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create run dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("restrict run dir: %w", err)
	}
	pid := os.Getpid()
	socket := filepath.Join(dir, fmt.Sprintf("%d.sock", pid))
	if len(socket) > maxSocketPath {
		short := filepath.Join(os.TempDir(), fmt.Sprintf("anvil-%d", os.Getuid()))
		if err := os.MkdirAll(short, 0o700); err != nil {
			return nil, fmt.Errorf("create socket dir: %w", err)
		}
		socket = filepath.Join(short, fmt.Sprintf("%d.sock", pid))
	}
	_ = os.Remove(socket)
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", socket, err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("restrict socket: %w", err)
	}
	info := s.info()
	ep := api.Endpoint{
		PID: pid, Socket: socket, WorkingDir: info.Instance.WorkingDir,
		ChiefSessionIDs: info.Instance.ChiefSessionIDs, BuildID: s.buildID, Protocol: api.Protocol,
	}
	runFile := filepath.Join(dir, fmt.Sprintf("%d.json", pid))
	raw, err := json.Marshal(ep)
	if err == nil {
		err = os.WriteFile(runFile, raw, 0o600)
	}
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("write run file: %w", err)
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ConnContext:       s.ConnContext,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("The api server stopped", "error", err)
		}
	}()
	return &Listening{Endpoint: ep, srv: srv, runFile: runFile}, nil
}

// Close stops serving and removes the socket and run file. Open event
// streams end at once.
func (l *Listening) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := l.srv.Shutdown(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		err = l.srv.Close()
	}
	_ = os.Remove(l.runFile)
	_ = os.Remove(l.Endpoint.Socket)
	return err
}
