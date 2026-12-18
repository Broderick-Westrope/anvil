package apiserver

import (
	"strconv"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// idemTTL is how long a call's result answers retries with its key.
const idemTTL = 10 * time.Minute

// do runs fn once per key within idemTTL. A retry that arrives while the
// first call still runs waits for its result.
func (i *idempotency) do(key string, fn func() api.CallResponse) api.CallResponse {
	now := time.Now().Unix()
	i.mu.Lock()
	for k, e := range i.results {
		if e.at != 0 && now-e.at > int64(idemTTL/time.Second) {
			delete(i.results, k)
		}
	}
	if e, ok := i.results[key]; ok {
		i.mu.Unlock()
		<-e.done
		return e.resp
	}
	e := &idemEntry{done: make(chan struct{})}
	i.results[key] = e
	i.mu.Unlock()

	e.resp = fn()
	i.mu.Lock()
	e.at = time.Now().Unix()
	i.mu.Unlock()
	close(e.done)
	return e.resp
}

// clients tracks what each client ID is doing: its open streams, when it
// last called, and which streams to nudge for an immediate head.
type clients struct {
	mu   sync.Mutex
	byID map[string]*clientState
}

type clientState struct {
	streams  int
	lastSeen time.Time
	nudges   map[chan struct{}]struct{}
	// scopes is set by events.scope; a stream picks it up on its next
	// pass and sends a snapshot of the scopes it gained.
	scopes map[chan struct{}][]string
}

func newClients() *clients {
	return &clients{byID: map[string]*clientState{}}
}

func (c *clients) state(id string) *clientState {
	st, ok := c.byID[id]
	if !ok {
		st = &clientState{nudges: map[chan struct{}]struct{}{}, scopes: map[chan struct{}][]string{}}
		c.byID[id] = st
	}
	return st
}

func (c *clients) touch(id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state(id).lastSeen = time.Now()
}

// open registers a stream for id and returns the channel that nudges it,
// and a func to call when the stream ends, which reports whether it was
// the client's last stream; the client is then forgotten.
func (c *clients) open(id string) (chan struct{}, func() bool) {
	nudge := make(chan struct{}, 1)
	if id == "" {
		return nudge, func() bool { return false }
	}
	c.mu.Lock()
	st := c.state(id)
	st.streams++
	st.lastSeen = time.Now()
	st.nudges[nudge] = struct{}{}
	c.mu.Unlock()
	return nudge, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		st.streams--
		st.lastSeen = time.Now()
		delete(st.nudges, nudge)
		delete(st.scopes, nudge)
		if st.streams > 0 {
			return false
		}
		delete(c.byID, id)
		return true
	}
}

// nudge asks id's streams to send a head event now.
func (c *clients) nudge(id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.byID[id]
	if !ok {
		return
	}
	for ch := range st.nudges {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// setScopes replaces the scopes of id's streams and nudges them. It
// reports whether the client had a stream open.
func (c *clients) setScopes(id string, scopes []string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.byID[id]
	if !ok || len(st.nudges) == 0 {
		return false
	}
	for ch := range st.nudges {
		st.scopes[ch] = scopes
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return true
}

// takeScopes returns and clears a scope change pending for the stream
// nudged by ch.
func (c *clients) takeScopes(id string, ch chan struct{}) ([]string, bool) {
	if id == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.byID[id]
	if !ok {
		return nil, false
	}
	scopes, ok := st.scopes[ch]
	delete(st.scopes, ch)
	return scopes, ok
}

// hold is something a client keeps in place until it releases it or goes
// quiet, such as the queue dialog's hold on a session's queued prompts.
type hold struct {
	client  string
	release func()
}

// holds tracks every client's holds and releases those of clients that
// have gone quiet.
type holds struct {
	mu   sync.Mutex
	next int
	byID map[string]hold
}

func (h *holds) add(client string, release func()) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	id := "h" + strconv.Itoa(h.next)
	if h.byID == nil {
		h.byID = map[string]hold{}
	}
	h.byID[id] = hold{client: client, release: release}
	return id
}

// releaseHold releases id if client owns it, and reports whether it did.
func (h *holds) releaseHold(client, id string) bool {
	h.mu.Lock()
	held, ok := h.byID[id]
	if ok && held.client == client {
		delete(h.byID, id)
	}
	h.mu.Unlock()
	if !ok || held.client != client {
		return false
	}
	held.release()
	return true
}

// streaming counts the clients with an event stream open.
func (c *clients) streaming() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, st := range c.byID {
		if st.streams > 0 {
			n++
		}
	}
	return n
}

func (c *clients) connected(id string, quiet time.Duration, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.byID[id]
	return ok && (st.streams > 0 || now.Sub(st.lastSeen) <= quiet)
}

// quietClients returns the clients with no open stream that haven't been
// seen for longer than quiet, and forgets them. On a Unix socket an open
// stream proves the client is alive, because the server sees the peer's
// close at once.
func (c *clients) quietClients(quiet time.Duration, now time.Time) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for id, st := range c.byID {
		if st.streams == 0 && now.Sub(st.lastSeen) > quiet {
			out = append(out, id)
			delete(c.byID, id)
		}
	}
	return out
}

// releaseClient releases every hold of client.
func (h *holds) releaseClient(client string) {
	h.mu.Lock()
	var release []func()
	for id, held := range h.byID {
		if held.client == client {
			release = append(release, held.release)
			delete(h.byID, id)
		}
	}
	h.mu.Unlock()
	for _, fn := range release {
		fn()
	}
}

// Clients counts the clients with an event stream open.
func (s *Server) Clients() int { return s.clients.streaming() }

// LastInput is when a client last reported presence or made a call that
// changes something, zero when none has.
func (s *Server) LastInput() time.Time {
	at := s.lastInput.Load()
	if at == 0 {
		return time.Time{}
	}
	return time.Unix(0, at)
}

func (s *Server) noteInput() { s.lastInput.Store(time.Now().UnixNano()) }
