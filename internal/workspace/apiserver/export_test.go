package apiserver

import (
	"context"
	"net"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/permission"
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

// RunGit runs git as the server's change reader does.
var RunGit = runGit

// ReadChangesWith makes the server read leads' changes with git and gh.
// Call it before Listen.
func ReadChangesWith(s *Server, git, gh func(ctx context.Context, dir string, args ...string) (string, error)) {
	s.changes.reader = changeReader{git: git, gh: gh}
}

func WrittenFiles(ctx context.Context, s *Server, sessionID string) []string {
	work, _ := s.leadWork(ctx, sessionID)
	return work.files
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

func SetPromptTimer(s *Server, after func(d time.Duration, f func()) (stop func() bool)) {
	s.prompts.mu.Lock()
	defer s.prompts.mu.Unlock()
	s.prompts.afterFunc = after
}

func RecordNotification(s *Server, n notify.Notification) {
	s.rec.notification(pubsub.Event[notify.Notification]{Type: pubsub.CreatedEvent, Payload: n})
}

// RecordPermissionUpdate records an update to an open prompt, as the
// permission service publishes when a review of it finishes.
func RecordPermissionUpdate(s *Server, req permission.PermissionRequest) {
	s.rec.permission(pubsub.Event[permission.PermissionRequest]{Type: pubsub.UpdatedEvent, Payload: req})
}

func ReadUpdateAvailableWith(s *Server, read func() (app.UpdateAvailableMsg, bool)) {
	s.updateAvailable.Store(&read)
}

// PublishPromptDuringReaddress publishes req between a readdress reading
// the pending prompts and acting on them, as a prompt raised at that moment
// is, and reports whether req is still open afterwards.
func PublishPromptDuringReaddress(s *Server, req api.PermissionRequest) bool {
	p := s.prompts
	p.mu.Lock()
	pending := p.pending
	published := make(chan struct{})
	p.pending = func() []permission.PendingPermission {
		before := pending()
		go func() {
			p.publish(api.EventPermissionRequested, req)
			close(published)
		}()
		select {
		case <-published:
		case <-time.After(100 * time.Millisecond):
		}
		return before
	}
	p.mu.Unlock()
	p.readdress()
	<-published
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending = pending
	return p.find(req.ID) >= 0
}

// OwnSocketDir checks dir as the $TMPDIR socket fallback does, for user uid.
func OwnSocketDir(dir string, uid int) error { return ownSocketDir(dir, uid) }

// ReadArtifactsWithin gives a lead.artifacts read d instead of
// artifactsDeadline. Call it before Listen.
func ReadArtifactsWithin(s *Server, d time.Duration) {
	s.changes.artifactsDeadline = d
}

// HoldChangeReads takes every change read slot until release.
func HoldChangeReads(s *Server) (release func()) {
	for range cap(s.changes.reads) {
		s.changes.reads <- struct{}{}
	}
	return func() {
		for range cap(s.changes.reads) {
			<-s.changes.reads
		}
	}
}
