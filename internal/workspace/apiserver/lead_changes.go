package apiserver

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

const changesInterval = 30 * time.Second

type leadChanges struct {
	s      *Server
	reader changeReader

	reads chan struct{}
	// artifactsDeadline bounds a lead.artifacts read.
	artifactsDeadline time.Duration

	mu      sync.Mutex
	entries map[string]*changesEntry
}

const changesReads = 3

// artifactsTimeout keeps a lead.artifacts read inside the GUI's 10s call
// timeout.
const artifactsTimeout = 8 * time.Second

type changesEntry struct {
	changes    []api.LeadChange
	finishedAt int64
	readAt     time.Time
	reading    bool
	wanted     bool
	timer      bool
}

func newLeadChanges(s *Server) *leadChanges {
	return &leadChanges{s: s, reader: newChangeReader(), reads: make(chan struct{}, changesReads), artifactsDeadline: artifactsTimeout, entries: map[string]*changesEntry{}}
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
	l.Changes, l.Recorded = splitRecorded(e.changes, c.s.ws.Config().ResolvedNotesRoots())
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
	work, err := c.s.leadWork(c.s.ctx, leadID)
	changes, readErr := c.reader.read(c.s.ctx, work.files, work.dirs, shell.ReflogTag(leadID))
	err = errors.Join(err, readErr)
	if err != nil {
		slog.Warn("Failed to read every file a lead wrote; its changes may be short", "lead", leadID, "error", err)
	}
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

var fileTools = map[string]struct{}{tools.EditToolName: {}, tools.MultiEditToolName: {}, tools.WriteToolName: {}}

// leadWork is what a lead's tree wrote: files holds every file a write
// call named that didn't fail, touched only those whose call succeeded.
// unreadCalls joins why task calls couldn't be read; the walk took each
// one's child to be its derived session, so a resume's may be missing.
type leadWork struct {
	files       []string
	dirs        []string
	touched     map[string]*api.TouchedFile
	unreadCalls error
}

// touchedFiles are the files w's file tools wrote, newest first, ties by
// path.
func (w leadWork) touchedFiles() []api.TouchedFile {
	out := []api.TouchedFile{}
	for _, f := range w.touched {
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b api.TouchedFile) int {
		return cmp.Or(cmp.Compare(b.LastAt, a.LastAt), strings.Compare(a.Path, b.Path))
	})
	return out
}

// leadWork reads sessionID's tree, walking past a session it can't read
// until ctx ends; the error joins why, and it returns what it read.
func (s *Server) leadWork(ctx context.Context, sessionID string) (leadWork, error) {
	w := workWalk{s: s, work: leadWork{touched: map[string]*api.TouchedFile{}}, dirs: map[string]struct{}{}, seen: map[string]struct{}{}, files: map[string]struct{}{}, queue: []string{sessionID}}
	var errs []error
	for len(w.queue) > 0 && ctx.Err() == nil {
		id := w.queue[0]
		w.queue = w.queue[1:]
		if _, ok := w.seen[id]; !ok {
			w.seen[id] = struct{}{}
			errs = append(errs, w.session(ctx, id))
		}
	}
	return w.work, errors.Join(append(errs, ctx.Err())...)
}

type workWalk struct {
	s     *Server
	work  leadWork
	dirs  map[string]struct{}
	seen  map[string]struct{}
	files map[string]struct{}
	queue []string
}

func (w *workWalk) session(ctx context.Context, id string) error {
	msgs, err := w.s.app.Messages.List(ctx, id)
	if err != nil {
		return fmt.Errorf("read the messages of %s: %w", id, err)
	}
	dir := w.s.ws.WorkingDir()
	if sess, err := w.s.app.Sessions.Get(ctx, id); err == nil && sess.WorkingDir != "" {
		dir = sess.WorkingDir
	}
	resultIsError := map[string]bool{}
	for _, msg := range msgs {
		for _, result := range msg.ToolResults() {
			resultIsError[result.ToolCallID] = result.IsError
		}
	}
	for _, msg := range msgs {
		for _, call := range msg.ToolCalls() {
			switch call.Name {
			case tools.BashToolName:
				w.shell(call, dir)
			case agent.TaskToolName:
				w.queue = append(w.queue, w.child(ctx, msg.ID, call.ID))
			default:
				isError, finished := resultIsError[call.ID]
				if !isError {
					w.write(call, dir, msg.CreatedAt, finished)
				}
			}
		}
	}
	return nil
}

// child is the session a task call ran in: a resume continues the session
// its row links, and a call with no row, such as a failed one that may
// still have a child that wrote, or a row it can't read, has its derived
// ID.
func (w *workWalk) child(ctx context.Context, messageID, callID string) string {
	id := w.s.ws.CreateAgentToolSessionID(messageID, callID)
	call, err := w.s.app.Sessions.GetSubagentCall(ctx, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return id
	case err != nil:
		w.work.unreadCalls = errors.Join(w.work.unreadCalls, fmt.Errorf("read the task call %s: %w", id, err))
		return id
	}
	return cmp.Or(call.SessionID, id)
}

func (w *workWalk) shell(call message.ToolCall, dir string) {
	var in tools.BashParams
	if json.Unmarshal([]byte(call.Input), &in) != nil {
		return
	}
	ranIn := resolveDir(dir, in.WorkingDir)
	for _, d := range append([]string{ranIn}, commandDirs(ranIn, in.Command)...) {
		if _, ok := w.dirs[d]; !ok {
			w.dirs[d] = struct{}{}
			w.work.dirs = append(w.work.dirs, d)
		}
	}
}

// write records call's file, as touched only once it succeeded; createdAt
// is its message's, in Unix seconds.
func (w *workWalk) write(call message.ToolCall, dir string, createdAt int64, succeeded bool) {
	if _, ok := fileTools[call.Name]; !ok {
		return
	}
	var in struct {
		FilePath string `json:"file_path"`
	}
	if json.Unmarshal([]byte(call.Input), &in) != nil || in.FilePath == "" {
		return
	}
	path := filepath.Clean(resolveDir(dir, in.FilePath))
	if _, ok := w.files[path]; !ok {
		w.files[path] = struct{}{}
		w.work.files = append(w.work.files, path)
	}
	if !succeeded {
		return
	}
	at := call.StartedAt
	if at == 0 {
		at = time.Unix(createdAt, 0).UnixMilli()
	}
	f := w.work.touched[path]
	if f == nil {
		f = &api.TouchedFile{Path: path, FirstAt: at}
		w.work.touched[path] = f
	}
	f.FirstAt = min(f.FirstAt, at)
	f.LastAt = max(f.LastAt, at)
	f.Edits++
}
