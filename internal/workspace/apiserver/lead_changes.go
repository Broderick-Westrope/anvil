package apiserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
)

// changesInterval is the least time between two reads of one lead's
// changes, since the TUI marks a lead viewed on opening, on leaving and on
// each call's end.
const changesInterval = 30 * time.Second

// leadChanges keeps each lead's changes, read off the derived publisher's
// goroutine: when first seen, when a call of it finishes, and when a
// client views it, at most once per changesInterval.
type leadChanges struct {
	s      *Server
	reader changeReader

	mu      sync.Mutex
	entries map[string]*changesEntry
}

type changesEntry struct {
	changes    []api.LeadChange
	finishedAt int64
	readAt     time.Time
	reading    bool
	wanted     bool
}

func newLeadChanges(s *Server) *leadChanges {
	return &leadChanges{s: s, reader: newChangeReader(), entries: map[string]*changesEntry{}}
}

// attach sets l's changes to the last read, and starts a read when the
// lead is new, finished a call since, or a client asked for one.
func (c *leadChanges) attach(l *api.Lead) {
	if l.ClosedAt != 0 {
		c.mu.Lock()
		delete(c.entries, l.SessionID)
		c.mu.Unlock()
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[l.SessionID]
	if e == nil {
		e = &changesEntry{finishedAt: -1}
		c.entries[l.SessionID] = e
	}
	l.Changes = e.changes
	finished := e.finishedAt != l.FinishedAt
	if !finished && !e.wanted || e.reading {
		return
	}
	// Only views are rate limited; a finished call always reads again.
	if wait := changesInterval - time.Since(e.readAt); !finished && wait > 0 {
		time.AfterFunc(wait, func() { c.s.derived.poke(0) })
		return
	}
	e.reading = true
	e.wanted = false
	finishedAt := l.FinishedAt
	go c.read(l.SessionID, finishedAt)
}

// want asks for leadID's changes to be read again, as when it's viewed.
func (c *leadChanges) want(leadID string) {
	c.mu.Lock()
	if e := c.entries[leadID]; e != nil {
		e.wanted = true
	}
	c.mu.Unlock()
	c.s.derived.poke(0)
}

func (c *leadChanges) read(leadID string, finishedAt int64) {
	changes := c.reader.read(c.s.ctx, c.s.writtenFiles(c.s.ctx, leadID))
	c.mu.Lock()
	if e := c.entries[leadID]; e != nil {
		e.changes = changes
		e.finishedAt = finishedAt
		e.readAt = time.Now()
		e.reading = false
	}
	c.mu.Unlock()
	c.s.derived.poke(0)
}

// fileTools are the tools whose file_path input names a file they wrote.
var fileTools = map[string]bool{tools.EditToolName: true, tools.MultiEditToolName: true, tools.WriteToolName: true}

// writtenFiles returns the absolute paths file tools wrote in sessionID
// and the subagent sessions below it, which its task calls started.
func (s *Server) writtenFiles(ctx context.Context, sessionID string) []string {
	var files []string
	written := map[string]bool{}
	seen := map[string]bool{}
	queue := []string{sessionID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		msgs, err := s.app.Messages.List(ctx, id)
		if err != nil {
			continue
		}
		dir := s.ws.WorkingDir()
		if sess, err := s.app.Sessions.Get(ctx, id); err == nil && sess.WorkingDir != "" {
			dir = sess.WorkingDir
		}
		for _, msg := range msgs {
			for _, call := range msg.ToolCalls() {
				switch {
				case call.Name == agent.TaskToolName:
					queue = append(queue, s.ws.CreateAgentToolSessionID(msg.ID, call.ID))
				case fileTools[call.Name]:
					var in struct {
						FilePath string `json:"file_path"`
					}
					if json.Unmarshal([]byte(call.Input), &in) != nil || in.FilePath == "" {
						continue
					}
					path := in.FilePath
					if !filepath.IsAbs(path) {
						path = filepath.Join(dir, path)
					}
					if !written[path] {
						written[path] = true
						files = append(files, path)
					}
				}
			}
		}
	}
	return files
}

// current returns l's changes as of its latest finished call, reading them
// now when the last read is older, so a caller that routes by them never
// acts on a read still under way.
func (c *leadChanges) current(ctx context.Context, l api.Lead) []api.LeadChange {
	c.mu.Lock()
	e := c.entries[l.SessionID]
	if e != nil && !e.readAt.IsZero() && e.finishedAt == l.FinishedAt {
		changes := e.changes
		c.mu.Unlock()
		return changes
	}
	c.mu.Unlock()
	changes := c.reader.read(ctx, c.s.writtenFiles(ctx, l.SessionID))
	c.mu.Lock()
	if e := c.entries[l.SessionID]; e != nil && !e.reading {
		e.changes = changes
		e.finishedAt = l.FinishedAt
		e.readAt = time.Now()
	}
	c.mu.Unlock()
	return changes
}
