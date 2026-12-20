package apiserver

import (
	"context"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/lineage"
)

// caller is what the server knows about who made a request.
type caller struct {
	// agent is true when the peer process looks like something an agent
	// started rather than a person's client; see classifyPeer.
	agent  bool
	editor bool
	pid    int
}

// editorProcesses are the process names of the editors whose extensions
// may submit reviews, and editorHelpers the prefixes of their helper
// processes, whose names the kernel cuts to 15 or 16 bytes.
var (
	editorProcesses = map[string]bool{"Code": true, "code": true, "Cursor": true, "cursor": true}
	editorHelpers   = []string{"Code Helper", "Cursor Helper"}
)

func isEditor(name string) bool {
	if editorProcesses[name] {
		return true
	}
	for _, prefix := range editorHelpers {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

type connKey struct{}

// connState caches a connection's caller, which is fixed for its life.
type connState struct {
	conn   net.Conn
	once   sync.Once
	caller caller
	// classify is set by the listener; it is nil for connections the
	// server didn't accept itself (tests using httptest), which are
	// trusted as a person's client.
	classify func(net.Conn) caller
}

// ConnContext attaches the connection to its requests' contexts, so
// handlers can classify the peer. Use it as http.Server.ConnContext.
func (s *Server) ConnContext(ctx context.Context, c net.Conn) context.Context {
	classify := s.classifyConn
	if s.classifyOverride != nil {
		classify = s.classifyOverride
	}
	return context.WithValue(ctx, connKey{}, &connState{conn: c, classify: classify})
}

func callerOf(r *http.Request) caller {
	st, ok := r.Context().Value(connKey{}).(*connState)
	if !ok || st.classify == nil {
		return caller{}
	}
	st.once.Do(func() { st.caller = st.classify(st.conn) })
	return st.caller
}

// classifyConn decides whether the peer of a Unix socket connection is an
// agent, by classifyPeer. Anything it can't determine counts as an agent,
// so the check fails closed. It stops an agent accidentally or naively
// approving itself, not a determined one running as the same user.
func (s *Server) classifyConn(c net.Conn) caller {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return caller{agent: true}
	}
	pid, uid, err := peerCredentials(uc)
	if err != nil || uid != os.Getuid() {
		return caller{agent: true, pid: pid}
	}
	hasTTY, ancestors, err := lineage.Read(pid)
	if err != nil {
		return caller{agent: true, pid: pid}
	}
	tree := []int{pid}
	for _, a := range ancestors {
		tree = append(tree, a.PID)
	}
	underAnvil := jobstore.UnderLiveInstance(s.ctx, s.app.Queries, tree, os.Getpid())
	executable := func() (string, error) { return lineage.Executable(pid) }
	peer := classifyPeer(hasTTY, ancestors, underAnvil, executable, home.Dir())
	peer.pid = pid
	return peer
}

// classifyPeer decides whether a peer process is an agent: one descending
// from a live Anvil process (underAnvil), or one with no controlling
// terminal, since agent shells start in their own session without one,
// which also covers orphans reparented to launchd or init. An agent-looking
// peer with an editor ancestor is also marked editor, for the calls an
// editor extension may make (review.submit).
//
// The installed GUI is the exception: an app LaunchServices starts has no
// terminal and launchd for its parent, so a peer with no ancestors whose
// executable file, by its current path with symlinks resolved, is the
// installed GUI's is a person. Getting past the pin takes putting a
// program at the installed GUI's path, as replacing the app does, and
// release GUI builds have no scripting or inspect tooling, so they write
// only on input, which takes synthetic events to fake. executable is read
// only for such a peer; an error reading it, or no home directory, counts
// as an agent.
func classifyPeer(hasTTY bool, ancestors []lineage.Process, underAnvil bool, executable func() (string, error), home string) caller {
	if underAnvil {
		return caller{agent: true}
	}
	if hasTTY {
		return caller{}
	}
	if len(ancestors) == 0 && isInstalledGUI(executable, home) {
		return caller{}
	}
	editor := false
	for _, a := range ancestors {
		editor = editor || isEditor(a.Name)
	}
	return caller{agent: true, editor: editor}
}

// guiBundlePath is the installed GUI's executable within an Applications
// folder, the user's or the system's.
const guiBundlePath = "Applications/Anvil.app/Contents/MacOS/anvil-gui"

func isInstalledGUI(executable func() (string, error), home string) bool {
	exe, err := executable()
	if err != nil {
		return false
	}
	return exe == path.Join("/", guiBundlePath) || home != "" && exe == path.Join(home, guiBundlePath)
}
