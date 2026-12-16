package apiserver

import (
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
	scopes := parseScopes(q.Get(api.QueryScopes))
	nudge, closeStream := s.clients.open(client)
	defer closeStream()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	out := &sseWriter{w: w, j: s.j}
	cursor, resumed := s.j.ParseCursor(q.Get(api.QuerySince))
	if resumed {
		if _, ok := s.j.Since(cursor, 0); !ok {
			resumed = false
			out.event(api.Event{Seq: s.j.Cursor(s.j.Head()), Type: api.EventResync, Class: api.ClassOrdered})
		}
	} else if q.Get(api.QuerySince) != "" {
		out.event(api.Event{Seq: s.j.Cursor(s.j.Head()), Type: api.EventResync, Class: api.ClassOrdered})
	}
	if resumed {
		out.event(api.Event{Seq: s.j.Cursor(cursor), Type: api.EventResumed, Class: api.ClassOrdered})
	} else {
		cursor = s.writeSnapshot(out, scopes)
	}
	flusher.Flush()

	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for out.err == nil {
		changed := s.j.Changed()
		entries, ok := s.j.Since(cursor, readBatch)
		if !ok {
			out.event(api.Event{Seq: s.j.Cursor(s.j.Head()), Type: api.EventResync, Class: api.ClassOrdered})
			cursor = s.writeSnapshot(out, scopes)
			flusher.Flush()
			continue
		}
		if len(entries) > 0 {
			if len(entries) > coalesceAt {
				entries = journal.Coalesce(entries)
			}
			for _, e := range entries {
				if scopes.has(e.Scope) {
					out.entry(e)
				}
			}
			cursor = entries[len(entries)-1].Seq
			flusher.Flush()
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-changed:
		case <-ticker.C:
			out.head()
			flusher.Flush()
		case <-nudge:
			if next, ok := s.clients.takeScopes(client, nudge); ok {
				added := scopeSet{}
				for _, sc := range next {
					if !scopes.has(sc) {
						added = append(added, sc)
					}
				}
				scopes = next
				if len(added) > 0 {
					// Events up to the snapshot's cursor that the stream
					// hasn't sent are in scopes it already had, so it
					// carries on from the snapshot.
					s.writeSnapshotFrom(out, added, cursor)
				}
			}
			out.head()
			flusher.Flush()
		}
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
