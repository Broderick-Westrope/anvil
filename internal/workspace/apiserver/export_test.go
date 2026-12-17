package apiserver

import (
	"context"
	"net"
	"time"
)

// TreatPeersAs makes the server classify every connection's peer as an
// agent or as a person, instead of inspecting the peer process. Call it
// before Listen.
func TreatPeersAs(s *Server, agent bool) {
	s.classifyOverride = func(net.Conn) caller { return caller{agent: agent} }
}

// InspectPeers restores the real peer classification.
func InspectPeers(s *Server) { s.classifyOverride = nil }

// SetQuiet changes how long a client may go quiet before its holds are
// released, and how often that is checked.
func SetQuiet(s *Server, quiet, interval time.Duration) {
	s.quiet = quiet
	go s.janitor(interval)
}

// HoldCount returns how many holds clients keep.
func HoldCount(s *Server) int {
	s.holds.mu.Lock()
	defer s.holds.mu.Unlock()
	return len(s.holds.byID)
}

func WrittenFiles(ctx context.Context, s *Server, sessionID string) []string {
	files, _ := s.writtenFiles(ctx, sessionID)
	return files
}

// TreatPeersAsEditor makes the server classify every peer as an editor
// extension: an agent-looking process under VS Code or Cursor.
func TreatPeersAsEditor(s *Server) {
	s.classifyOverride = func(net.Conn) caller { return caller{agent: true, editor: true} }
}

func (s *Server) Poke() { s.derived.poke(0) }

// PokeQuestion tells the derived publisher that a lead question changed.
func PokeQuestion(s *Server, id int64) { s.derived.poke(id) }
