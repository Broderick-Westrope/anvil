package apiserver

import (
	"context"
	"net"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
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

// ReadCommandsWith makes the derived publisher read commands with read.
// Call it before the first publish that reads commands.
func ReadCommandsWith(s *Server, read func() ([]api.Command, error)) {
	s.derived.mu.Lock()
	defer s.derived.mu.Unlock()
	s.derived.readCommands = read
}

// PublishCommands asks the derived publisher to publish the commands and
// waits for the publish.
func PublishCommands(ctx context.Context, s *Server) error {
	s.derived.pokeCommands()
	return s.derived.flush(ctx)
}

// Flush waits for a derived publish.
func Flush(ctx context.Context, s *Server) error { return s.derived.flush(ctx) }

// SetPromptTimer replaces the timer that notifies every client of a
// prompt nobody views. Call it before the first prompt.
func SetPromptTimer(s *Server, after func(d time.Duration, f func()) (stop func() bool)) {
	s.prompts.mu.Lock()
	defer s.prompts.mu.Unlock()
	s.prompts.afterFunc = after
}

// RecordNotification records n as if the agent had published it, since a
// test's app has no agent notification broker.
func RecordNotification(s *Server, n notify.Notification) {
	s.rec.notification(pubsub.Event[notify.Notification]{Type: pubsub.CreatedEvent, Payload: n})
}

// ReadUpdateAvailableWith makes the instance read the newer release with
// read instead of from the app.
func ReadUpdateAvailableWith(s *Server, read func() (app.UpdateAvailableMsg, bool)) {
	s.updateAvailable.Store(&read)
}
