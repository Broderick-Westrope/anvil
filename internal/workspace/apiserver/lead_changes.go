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
	"github.com/Broderick-Westrope/anvil/internal/message"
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

	// reads bounds how many leads' changes are read at once.
	reads chan struct{}

	mu      sync.Mutex
	entries map[string]*changesEntry
}

// changesReads is how many leads' changes may be read at once.
const changesReads = 3

type changesEntry struct {
	changes    []api.LeadChange
	finishedAt int64
	readAt     time.Time
	reading    bool
	wanted     bool
	// timer is set while a wake is pending for a view's rate limit.
	timer bool
}

func newLeadChanges(s *Server) *leadChanges {
	return &leadChanges{s: s, reader: newChangeReader(), reads: make(chan struct{}, changesReads), entries: map[string]*changesEntry{}}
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
		if !e.timer {
			e.timer = true
			time.AfterFunc(wait, func() {
				c.mu.Lock()
				e.timer = false
				c.mu.Unlock()
				c.s.derived.poke(0)
			})
		}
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
	c.reads <- struct{}{}
	changes := c.reader.read(c.s.ctx, c.s.writtenFiles(c.s.ctx, leadID))
	<-c.reads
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
// and the subagent sessions below it, which its task calls started, each
// once.
func (s *Server) writtenFiles(ctx context.Context, sessionID string) []string {
	w := writtenWalk{s: s, written: map[string]bool{}, seen: map[string]bool{}, queue: []string{sessionID}}
	for len(w.queue) > 0 {
		id := w.queue[0]
		w.queue = w.queue[1:]
		if !w.seen[id] {
			w.seen[id] = true
			w.session(ctx, id)
		}
	}
	return w.files
}

// writtenWalk walks a session tree for the files its file tools wrote.
type writtenWalk struct {
	s       *Server
	files   []string
	written map[string]bool
	seen    map[string]bool
	queue   []string
}

func (w *writtenWalk) session(ctx context.Context, id string) {
	msgs, err := w.s.app.Messages.List(ctx, id)
	if err != nil {
		return
	}
	dir := w.s.ws.WorkingDir()
	if sess, err := w.s.app.Sessions.Get(ctx, id); err == nil && sess.WorkingDir != "" {
		dir = sess.WorkingDir
	}
	for _, msg := range msgs {
		for _, call := range msg.ToolCalls() {
			w.call(msg.ID, call, dir)
		}
	}
}

// call follows a task call into its child session, and notes the file a
// file tool wrote, relative paths taken against dir.
func (w *writtenWalk) call(messageID string, call message.ToolCall, dir string) {
	if call.Name == agent.TaskToolName {
		w.queue = append(w.queue, w.s.ws.CreateAgentToolSessionID(messageID, call.ID))
		return
	}
	if !fileTools[call.Name] {
		return
	}
	var in struct {
		FilePath string `json:"file_path"`
	}
	if json.Unmarshal([]byte(call.Input), &in) != nil || in.FilePath == "" {
		return
	}
	path := in.FilePath
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	if !w.written[path] {
		w.written[path] = true
		w.files = append(w.files, path)
	}
}

// routeKeys returns what review routing matches l on, from its cached
// changes when they're up to date with its last finished call, else read
// now without gh, so routing never waits on GitHub or a read under way.
func (c *leadChanges) routeKeys(ctx context.Context, l api.Lead) []api.LeadChange {
	c.mu.Lock()
	e := c.entries[l.SessionID]
	working := l.DisplayState == "working"
	if e != nil && !e.readAt.IsZero() && e.finishedAt == l.FinishedAt && !working {
		changes := e.changes
		c.mu.Unlock()
		return changes
	}
	c.mu.Unlock()
	// A working lead may have written since its last read.
	return c.reader.routeKeys(ctx, c.s.writtenFiles(ctx, l.SessionID))
}
