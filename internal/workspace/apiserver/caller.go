package apiserver

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/jobstore"
)

// caller is what the server knows about who made a request.
type caller struct {
	// agent is true when the peer process looks like something an agent
	// started rather than a person's client; see classifyPeer.
	agent  bool
	editor bool
	pid    int
}

type process struct {
	pid  int
	name string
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
// agent: a process descending from any live Anvil process, or one with no
// controlling terminal (agent shells start in their own session without
// one, which also covers orphans reparented to launchd or init). Anything
// it can't determine counts as an agent, so the check fails closed. It
// stops an agent accidentally or naively approving itself, not a
// determined one running as the same user. An agent-looking peer with an
// editor ancestor and no Anvil one is also marked editor, for the calls an
// editor extension may make (review.submit).
func (s *Server) classifyConn(c net.Conn) caller {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return caller{agent: true}
	}
	pid, uid, err := peerCredentials(uc)
	if err != nil || uid != os.Getuid() {
		return caller{agent: true, pid: pid}
	}
	anvils := s.anvilPIDs()
	if anvils[pid] {
		return caller{agent: true, pid: pid}
	}
	hasTTY, ancestors, err := processLineage(pid)
	if err != nil {
		return caller{agent: true, pid: pid}
	}
	editor := false
	for _, a := range ancestors {
		if anvils[a.pid] {
			return caller{agent: true, pid: pid}
		}
		editor = editor || isEditor(a.name)
	}
	if !hasTTY {
		return caller{agent: true, editor: editor, pid: pid}
	}
	return caller{pid: pid}
}

// anvilPIDs lists the processes of every live Anvil instance this server
// knows of: itself and every live instance registered in the database. A
// dead instance's row is left out, so a reused pid can't make the user's
// shell look like an agent.
func (s *Server) anvilPIDs() map[int]bool {
	pids := map[int]bool{os.Getpid(): true}
	if s.app.Queries == nil {
		return pids
	}
	instances, err := s.app.Queries.ListAnvilInstances(s.ctx)
	if err != nil {
		return pids
	}
	now := time.Now()
	for _, in := range instances {
		if !jobstore.InstanceRowDead(in, now, "") {
			pids[int(in.Pid)] = true
		}
	}
	return pids
}

// Ancestors returns pid's ancestor processes, parent first, or nil when
// they can't be read. A client uses it to find the host it runs under.
func Ancestors(pid int) []int {
	_, ancestors, err := processLineage(pid)
	if err != nil {
		return nil
	}
	var out []int
	for _, a := range ancestors {
		out = append(out, a.pid)
	}
	return out
}
