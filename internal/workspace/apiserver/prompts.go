package apiserver

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

const unviewedPromptWait = 30 * time.Second

type prompts struct {
	s       *Server
	changed chan struct{}

	mu        sync.Mutex
	open      []*openPrompt
	afterFunc func(d time.Duration, f func()) (stop func() bool)
	pending   func() []permission.PendingPermission
}

type openPrompt struct {
	req      api.PermissionRequest
	stopWait func() bool
	notified bool
}

func newPrompts(s *Server) *prompts {
	return &prompts{
		s: s, changed: make(chan struct{}, 1),
		afterFunc: func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop },
		pending:   s.ws.PermissionsPending,
	}
}

func (p *prompts) poke() {
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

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

func (p *prompts) resolve(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = slices.DeleteFunc(p.open, func(o *openPrompt) bool { return o.req.ID == id && o.forget() })
}

func (p *prompts) readdress() {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Read under mu, so a prompt published meanwhile can't be dropped as
	// no longer waiting.
	waiting := p.waitingIDs()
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

func (p *prompts) find(id string) int {
	return slices.IndexFunc(p.open, func(o *openPrompt) bool { return o.req.ID == id })
}

func (o *openPrompt) forget() bool {
	if o.stopWait != nil {
		o.stopWait()
		o.stopWait = nil
	}
	return true
}

func (p *prompts) waitingIDs() map[string]bool {
	waiting := map[string]bool{}
	for _, w := range p.pending() {
		waiting[w.ID] = true
	}
	return waiting
}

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

func (s *Server) audienceOf(sessionID string) api.Audience {
	return s.audienceOfRoot(cmp.Or(s.app.SessionRoot(s.ctx, sessionID), sessionID))
}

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
