package apiserver

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/api"
)

// unviewedPromptWait is how long a prompt nobody views waits before every
// client is notified of it.
const unviewedPromptWait = 30 * time.Second

// prompts keeps each open permission prompt as last published, so a
// change in who views its session tree can readdress it.
type prompts struct {
	s *Server
	// changed says presence changed; capacity 1, non-blocking sends.
	changed chan struct{}

	mu sync.Mutex
	// open are the published prompts not yet resolved, oldest first.
	open []*openPrompt
	// afterFunc runs f after d unless stopped, as time.AfterFunc does.
	afterFunc func(d time.Duration, f func()) (stop func() bool)
}

type openPrompt struct {
	req api.PermissionRequest
	// stopWait stops the countdown to notifying every client; nil when
	// none runs.
	stopWait func() bool
	notified bool
}

func newPrompts(s *Server) *prompts {
	return &prompts{
		s: s, changed: make(chan struct{}, 1),
		afterFunc: func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop },
	}
}

// poke says presence may have changed. It never blocks, so it's safe to
// call from anywhere, as long as the presence lock isn't held.
func (p *prompts) poke() {
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

// run readdresses the open prompts after each presence change until the
// server's context ends. It runs on its own goroutine so readdressing
// never happens under the presence lock or a prompt slot.
func (p *prompts) run() {
	for {
		select {
		case <-p.s.ctx.Done():
			return
		case <-p.changed:
			p.readdress()
		}
	}
}

// publish records a prompt, or an update to one, addressed to its
// audience as of now.
func (p *prompts) publish(typ string, req api.PermissionRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	req.Audience = p.s.audienceOfRoot(rootOf(req))
	if i := p.find(req.ID); i >= 0 {
		p.open[i].req = req
		p.countdown(p.open[i])
	} else if typ == api.EventPermissionRequested {
		o := &openPrompt{req: req}
		p.open = append(p.open, o)
		p.countdown(o)
	}
	p.s.rec.recordPrompt(typ, req)
}

// resolve forgets an answered prompt.
func (p *prompts) resolve(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = slices.DeleteFunc(p.open, func(o *openPrompt) bool { return o.req.ID == id && o.forget() })
}

// readdress republishes each open prompt whose audience changed. A prompt
// that stopped waiting without an answer, as when its turn was cancelled,
// is dropped.
func (p *prompts) readdress() {
	waiting := p.waitingIDs()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = slices.DeleteFunc(p.open, func(o *openPrompt) bool { return !waiting[o.req.ID] && o.forget() })
	for _, o := range p.open {
		audience := p.s.audienceOfRoot(rootOf(o.req))
		if sameAudience(audience, o.req.Audience) {
			continue
		}
		o.req.Audience = audience
		p.countdown(o)
		p.s.rec.recordPrompt(api.EventPermissionReviewed, o.req)
	}
}

// countdown starts the wait to notify every client of o while nobody
// views it, and stops it once someone does. p.mu must be held.
func (p *prompts) countdown(o *openPrompt) {
	switch {
	case !o.req.Audience.All && o.stopWait != nil:
		o.stopWait()
		o.stopWait = nil
	case o.req.Audience.All && o.stopWait == nil && !o.notified:
		id := o.req.ID
		o.stopWait = p.afterFunc(unviewedPromptWait, func() { p.unviewed(id) })
	}
}

// unviewed notifies every client of prompt id, if nobody views it yet.
func (p *prompts) unviewed(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.find(id)
	if i < 0 || !p.open[i].req.Audience.All || p.open[i].notified {
		return
	}
	o := p.open[i]
	o.notified = true
	o.stopWait = nil
	n := api.Notification{
		SessionID: o.req.SessionID, Type: string(notify.TypePermissionWaiting), Detail: o.req.ToolName,
		Audience: api.Audience{All: true},
	}
	if sess, err := p.s.ws.GetSession(p.s.ctx, o.req.SessionID); err == nil {
		n.SessionTitle = sess.Title
	}
	p.s.rec.record(api.EventNotification, api.ClassOrdered, api.ScopeGlobal, "", n)
}

// find returns the index of open prompt id, or -1. p.mu must be held.
func (p *prompts) find(id string) int {
	return slices.IndexFunc(p.open, func(o *openPrompt) bool { return o.req.ID == id })
}

// forget stops o's countdown and reports true, for slices.DeleteFunc.
func (o *openPrompt) forget() bool {
	if o.stopWait != nil {
		o.stopWait()
		o.stopWait = nil
	}
	return true
}

func (p *prompts) waitingIDs() map[string]bool {
	waiting := map[string]bool{}
	for _, w := range p.s.ws.PermissionsPending() {
		waiting[w.ID] = true
	}
	return waiting
}

// waitingPrompts returns the prompts still waiting for a person, oldest
// first, as last published.
func (p *prompts) waitingPrompts() []api.PermissionRequest {
	waiting := p.waitingIDs()
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []api.PermissionRequest
	for _, o := range p.open {
		if waiting[o.req.ID] {
			out = append(out, o.req)
		}
	}
	return out
}

func rootOf(req api.PermissionRequest) string {
	return cmp.Or(req.RootSessionID, req.SessionID)
}

func sameAudience(a, b api.Audience) bool {
	return a.All == b.All && slices.Equal(a.ClientIDs, b.ClientIDs)
}

// audienceOf returns the clients viewing a session in sessionID's session
// tree, or every client when none does.
func (s *Server) audienceOf(sessionID string) api.Audience {
	return s.audienceOfRoot(cmp.Or(s.app.SessionRoot(s.ctx, sessionID), sessionID))
}

// audienceOfRoot returns the clients viewing a session in root's session
// tree, or every client when none does.
func (s *Server) audienceOfRoot(root string) api.Audience {
	var ids []string
	for sessionID, clients := range s.app.SessionViewers() {
		if cmp.Or(s.app.SessionRoot(s.ctx, sessionID), sessionID) == root {
			ids = append(ids, clients...)
		}
	}
	if len(ids) == 0 {
		return api.Audience{All: true}
	}
	slices.Sort(ids)
	return api.Audience{ClientIDs: slices.Compact(ids)}
}
