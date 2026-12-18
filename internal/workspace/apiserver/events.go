package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/journal"
)

const (
	heartbeat = 15 * time.Second
	// readBatch is how many entries a stream reads per pass; a pass that
	// reads more than coalesceAt is behind, and merges by class.
	readBatch  = 1024
	coalesceAt = 256
)

// scopeSet is what a stream subscribed to. "session:*" matches every
// session's scope.
type scopeSet []string

func parseScopes(raw string) scopeSet {
	var out scopeSet
	for s := range strings.SplitSeq(raw, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		out = scopeSet{api.ScopeGlobal}
	}
	return out
}

func (s scopeSet) has(scope string) bool {
	if slices.Contains(s, scope) {
		return true
	}
	return strings.HasPrefix(scope, api.ScopeSessionPrefix) && slices.Contains(s, api.ScopeSessionPrefix+"*")
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	q := r.URL.Query()
	client := q.Get(api.QueryClient)
	if client == "" {
		client = r.Header.Get(api.HeaderClient)
	}
	nudge, closeStream := s.clients.open(client)
	defer func() {
		if closeStream() {
			s.holds.releaseClient(client)
			s.forgetClient(client)
		}
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	es := &eventStream{
		s: s, out: &sseWriter{w: w, j: s.j}, flush: flusher.Flush,
		client: client, scopes: parseScopes(q.Get(api.QueryScopes)), nudge: nudge,
	}
	es.start(q.Get(api.QuerySince))
	es.run(r.Context())
}

// eventStream is one client's open stream: where it is in the journal and
// what it subscribed to.
type eventStream struct {
	s      *Server
	out    *sseWriter
	flush  func()
	client string
	scopes scopeSet
	cursor uint64
	nudge  chan struct{}
}

// start sends the first event: resumed when since is a cursor the journal
// still holds, otherwise resync (for a cursor it can't serve) and a
// snapshot.
func (es *eventStream) start(since string) {
	j := es.s.j
	cursor, ok := j.ParseCursor(since)
	if ok {
		_, ok = j.Since(cursor, 0)
	}
	switch {
	case ok:
		es.cursor = cursor
		es.out.event(api.Event{Seq: j.Cursor(cursor), Type: api.EventResumed, Class: api.ClassOrdered})
	case since != "":
		es.out.event(api.Event{Seq: j.Cursor(j.Head()), Type: api.EventResync, Class: api.ClassOrdered})
		es.cursor = es.s.writeSnapshot(es.out, es.scopes)
	default:
		es.cursor = es.s.writeSnapshot(es.out, es.scopes)
	}
	es.flush()
}

// run sends entries as they arrive until the client or instance goes.
func (es *eventStream) run(ctx context.Context) {
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for es.out.err == nil {
		changed := es.s.j.Changed()
		if es.pass() {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-es.s.ctx.Done():
			return
		case <-changed:
		case <-ticker.C:
			es.out.head()
			es.flush()
		case <-es.nudge:
			es.rescope()
			es.out.head()
			es.flush()
		}
	}
}

// pass sends what the journal holds after the cursor and reports whether
// it sent anything. A reader that fell off the ring gets resync and a new
// snapshot; one that is behind gets its batch merged by class.
func (es *eventStream) pass() bool {
	j := es.s.j
	entries, ok := j.Since(es.cursor, readBatch)
	if !ok {
		es.out.event(api.Event{Seq: j.Cursor(j.Head()), Type: api.EventResync, Class: api.ClassOrdered})
		es.cursor = es.s.writeSnapshot(es.out, es.scopes)
		es.flush()
		return true
	}
	if len(entries) == 0 {
		return false
	}
	if len(entries) > coalesceAt {
		entries = journal.Coalesce(entries)
	}
	for _, e := range entries {
		if es.scopes.has(e.Scope) {
			es.out.entry(e)
		}
	}
	es.cursor = entries[len(entries)-1].Seq
	es.flush()
	return true
}

// rescope applies a scope change from events.scope, sending a snapshot of
// the scopes it gained. Events up to the cursor that the stream didn't
// send belong to scopes it had, so it carries on from the same cursor.
func (es *eventStream) rescope() {
	next, ok := es.s.clients.takeScopes(es.client, es.nudge)
	if !ok {
		return
	}
	added := scopeSet{}
	for _, sc := range next {
		if !es.scopes.has(sc) {
			added = append(added, sc)
		}
	}
	es.scopes = next
	if len(added) > 0 {
		es.s.writeSnapshotFrom(es.out, added, es.cursor)
	}
}

// writeSnapshot sends a snapshot of scopes and returns the cursor it is
// consistent with. The head is read before the state, so every change
// after it arrives as an event, and state events are full values that may
// safely apply over a snapshot that already includes them.
func (s *Server) writeSnapshot(out *sseWriter, scopes scopeSet) uint64 {
	head := s.j.Head()
	out.event(api.Event{
		Seq: s.j.Cursor(head), Type: api.EventSnapshot, Class: api.ClassOrdered,
		Data: mustJSON(api.Snapshot{Seq: s.j.Cursor(head), Scopes: s.snapshot(scopes)}),
	})
	return head
}

// writeSnapshotFrom sends a snapshot of added scopes for a stream already
// at cursor, without moving it.
func (s *Server) writeSnapshotFrom(out *sseWriter, added scopeSet, cursor uint64) {
	out.event(api.Event{
		Seq: s.j.Cursor(cursor), Type: api.EventSnapshot, Class: api.ClassOrdered,
		Data: mustJSON(api.Snapshot{Seq: s.j.Cursor(cursor), Scopes: s.snapshot(added)}),
	})
}

// sseWriter writes events in the text/event-stream framing and remembers
// the first write error, after which the stream ends.
type sseWriter struct {
	w   http.ResponseWriter
	j   *journal.Journal
	err error
}

func (o *sseWriter) event(e api.Event) {
	if o.err != nil {
		return
	}
	data, err := json.Marshal(e)
	if err != nil {
		o.err = err
		return
	}
	_, o.err = fmt.Fprintf(o.w, "id: %s\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, data)
}

func (o *sseWriter) entry(e journal.Entry) {
	data := e.Data
	if e.Append != nil {
		data = mustJSON(e.Append)
	}
	o.event(api.Event{Seq: o.j.Cursor(e.Seq), Type: e.Type, Class: e.Class, Scope: e.Scope, Key: e.Key, Data: data})
}

func (o *sseWriter) head() {
	seq := o.j.Cursor(o.j.Head())
	o.event(api.Event{Seq: seq, Type: api.EventHead, Class: api.ClassOrdered})
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`null`)
	}
	return raw
}
