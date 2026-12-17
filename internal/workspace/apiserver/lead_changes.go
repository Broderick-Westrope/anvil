package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
)

const changesInterval = 30 * time.Second

type leadChanges struct {
	s      *Server
	reader changeReader

	reads chan struct{}

	mu      sync.Mutex
	entries map[string]*changesEntry
}

const changesReads = 3

type changesEntry struct {
	changes    []api.LeadChange
	finishedAt int64
	readAt     time.Time
	reading    bool
	wanted     bool
	timer      bool
}

func newLeadChanges(s *Server) *leadChanges {
	return &leadChanges{s: s, reader: newChangeReader(), reads: make(chan struct{}, changesReads), entries: map[string]*changesEntry{}}
}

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
	files, err := c.s.writtenFiles(c.s.ctx, leadID)
	if err != nil {
		slog.Warn("Failed to read every file a lead wrote; its changes may be short", "lead", leadID, "error", err)
	}
	changes := c.reader.read(c.s.ctx, files)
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

var fileTools = map[string]bool{tools.EditToolName: true, tools.MultiEditToolName: true, tools.WriteToolName: true}

// writtenFiles lists the files sessionID's tree wrote. On an error it
// returns what it read before it.
func (s *Server) writtenFiles(ctx context.Context, sessionID string) ([]string, error) {
	w := writtenWalk{s: s, written: map[string]bool{}, seen: map[string]bool{}, queue: []string{sessionID}}
	for len(w.queue) > 0 {
		id := w.queue[0]
		w.queue = w.queue[1:]
		if !w.seen[id] {
			w.seen[id] = true
			if err := w.session(ctx, id); err != nil {
				return w.files, err
			}
		}
	}
	return w.files, nil
}

type writtenWalk struct {
	s       *Server
	files   []string
	written map[string]bool
	seen    map[string]bool
	queue   []string
}

func (w *writtenWalk) session(ctx context.Context, id string) error {
	msgs, err := w.s.app.Messages.List(ctx, id)
	if err != nil {
		return fmt.Errorf("read the messages of %s: %w", id, err)
	}
	dir := w.s.ws.WorkingDir()
	if sess, err := w.s.app.Sessions.Get(ctx, id); err == nil && sess.WorkingDir != "" {
		dir = sess.WorkingDir
	}
	failed := map[string]bool{}
	for _, msg := range msgs {
		for _, result := range msg.ToolResults() {
			if result.IsError {
				failed[result.ToolCallID] = true
			}
		}
	}
	for _, msg := range msgs {
		for _, call := range msg.ToolCalls() {
			// A failed task call may still have a child that wrote, and a
			// later resume writes in that same child.
			if call.Name == agent.TaskToolName || !failed[call.ID] {
				w.call(msg.ID, call, dir)
			}
		}
	}
	return nil
}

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
