package apiserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
)

// maxSocketPath is the longest Unix socket path every supported OS accepts
// (macOS's sun_path holds 104 bytes including the terminator).
const maxSocketPath = 103

// Listening is a server bound to its socket.
type Listening struct {
	Endpoint api.Endpoint
	srv      *http.Server
	runFile  string
	// stopKeeping stops a host's endpoint rewrites and waits for them to
	// end; nil for a window.
	stopKeeping func()
	// states hands state changes to the endpoint rewrites, and kept is
	// closed once they end; both nil for a window.
	states chan api.HostState
	kept   chan struct{}
}

// RunDir is where listening instances put their run files.
func RunDir(dataDir string) string { return filepath.Join(dataDir, "run") }

// Listen binds the server to a socket only the current user can reach and
// writes its run file. Windows isn't served yet.
func (s *Server) Listen(dataDir string) (*Listening, error) {
	pid := os.Getpid()
	dir := RunDir(dataDir)
	ln, socket, err := s.bind(dir, strconv.Itoa(pid))
	if err != nil {
		return nil, err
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
	return s.serve(ln, ep, runFile), nil
}

// HostOptions are the host fields ListenHost writes to its endpoint file.
type HostOptions struct {
	Key        string
	Executable string
	StartToken int64
	EnvDigest  string
	// DirID is the identity of the host's directory (hosts.DirID).
	DirID string
	// OnStop is called when a client asks the host to stop with a
	// confirmed instance.stop. It must not block.
	OnStop func()
	// OnPanes, when set, hears each change to the Herdr panes of the
	// clients viewing a session, most recently focused first.
	OnPanes func(panes []string)
	// Reload, when set, restarts the host in place for instance.reload: it
	// checks the new binary and starts the restart, or refuses with an
	// *api.Error such as preflight_failed and changes nothing.
	Reload func(ctx context.Context) error
}

// ListenHost binds a host's socket and marks its endpoint file ready. The
// caller holds the host lock for opts.Key. Until Close, the file is
// rewritten as the host's live sessions change.
func (s *Server) ListenHost(dataDir string, opts HostOptions) (*Listening, error) {
	dir := RunDir(dataDir)
	ln, socket, err := s.bind(dir, opts.Key)
	if err != nil {
		return nil, err
	}
	s.onStop = opts.OnStop
	s.onReload = opts.Reload
	info := s.info()
	ep := api.Endpoint{
		PID: os.Getpid(), Socket: socket, WorkingDir: info.Instance.WorkingDir,
		ChiefSessionIDs: info.Instance.ChiefSessionIDs, BuildID: s.buildID, Protocol: api.Protocol,
		Key: opts.Key, Executable: opts.Executable, StartToken: opts.StartToken, State: api.HostReady,
		SessionIDs: s.liveSessions(), EnvDigest: opts.EnvDigest, DirID: opts.DirID,
	}
	if err := hosts.WriteEndpoint(dir, ep); err != nil {
		_ = ln.Close()
		return nil, err
	}
	l := s.serve(ln, ep, filepath.Join(dir, opts.Key+".json"))
	stop := make(chan struct{})
	done := make(chan struct{})
	l.states = make(chan api.HostState)
	l.kept = done
	go func() {
		defer close(done)
		s.keepEndpoint(dir, ep, opts.OnPanes, l.states, stop)
	}()
	l.stopKeeping = sync.OnceFunc(func() {
		close(stop)
		<-done
	})
	return l, nil
}

// SetState writes a host's state to its endpoint file through the same
// writer as its live sessions, so neither overwrites the other. It does
// nothing for a window or once Close has begun.
func (l *Listening) SetState(state api.HostState) {
	if l.states == nil {
		return
	}
	select {
	case l.states <- state:
	case <-l.kept:
	}
}

// bind listens on <dir>/<name>.sock, or under $TMPDIR when that path is too
// long for a socket.
func (s *Server) bind(dir, name string) (net.Listener, string, error) {
	if runtime.GOOS == "windows" {
		return nil, "", errors.New("anvil serve isn't available on Windows yet")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("create run dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("restrict run dir: %w", err)
	}
	socket := filepath.Join(dir, name+".sock")
	if len(socket) > maxSocketPath {
		short := filepath.Join(os.TempDir(), fmt.Sprintf("anvil-%d", os.Getuid()))
		if err := ownSocketDir(short); err != nil {
			return nil, "", err
		}
		runDirSum := sha256.Sum256([]byte(dir))
		socket = filepath.Join(short, hex.EncodeToString(runDirSum[:4])+"-"+name+".sock")
	}
	_ = os.Remove(socket)
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		return nil, "", fmt.Errorf("listen on %s: %w", socket, err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = ln.Close()
		return nil, "", fmt.Errorf("restrict socket: %w", err)
	}
	return ln, socket, nil
}

// ownSocketDir creates dir for this user only, or checks that an existing
// one is a real directory this user owns and tightens it to 0700. $TMPDIR
// can be shared, so another user could have made the directory first.
func ownSocketDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create socket dir: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("check socket dir: %w", err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("socket dir %s is a symlink; remove it", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("socket dir %s isn't a directory; remove it", dir)
	}
	if uid, ok := fileOwner(info); !ok || uid != os.Getuid() {
		return fmt.Errorf("socket dir %s isn't owned by you; remove it", dir)
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("restrict socket dir: %w", err)
		}
	}
	return nil
}

func (s *Server) serve(ln net.Listener, ep api.Endpoint, runFile string) *Listening {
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
	return &Listening{Endpoint: ep, srv: srv, runFile: runFile}
}

// Close stops serving and removes the socket and run file. Open event
// streams end at once.
func (l *Listening) Close() error {
	err := l.StopServing()
	_ = os.Remove(l.runFile)
	return err
}

// StopServing is Close that leaves the run file, so a stopping host's
// endpoint still says it is stopping until the host exits and removes it.
func (l *Listening) StopServing() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := l.srv.Shutdown(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		err = l.srv.Close()
	}
	if l.stopKeeping != nil {
		l.stopKeeping()
	}
	_ = os.Remove(l.Endpoint.Socket)
	return err
}
