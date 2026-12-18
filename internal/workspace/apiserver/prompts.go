package apiserver

import (
	"cmp"
	"slices"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// prompts keeps each open permission prompt as last published, so a
// change in who views its session tree can readdress it.
type prompts struct {
	s *Server
	// changed says presence changed; capacity 1, non-blocking sends.
	changed chan struct{}

	mu sync.Mutex
	// open are the published prompts not yet resolved, oldest first.
	open []api.PermissionRequest
}

func newPrompts(s *Server) *prompts {
	return &prompts{s: s, changed: make(chan struct{}, 1)}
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
	if i := slices.IndexFunc(p.open, func(o api.PermissionRequest) bool { return o.ID == req.ID }); i >= 0 {
		p.open[i] = req
	} else if typ == api.EventPermissionRequested {
		p.open = append(p.open, req)
	}
	p.s.rec.recordPrompt(typ, req)
}

// resolve forgets an answered prompt.
func (p *prompts) resolve(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = slices.DeleteFunc(p.open, func(o api.PermissionRequest) bool { return o.ID == id })
}

// readdress republishes each open prompt whose audience changed. A prompt
// that stopped waiting without an answer, as when its turn was cancelled,
// is dropped.
func (p *prompts) readdress() {
	waiting := map[string]bool{}
	for _, w := range p.s.ws.PermissionsPending() {
		waiting[w.ID] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = slices.DeleteFunc(p.open, func(o api.PermissionRequest) bool { return !waiting[o.ID] })
	for i, req := range p.open {
		audience := p.s.audienceOfRoot(rootOf(req))
		if sameAudience(audience, req.Audience) {
			continue
		}
		req.Audience = audience
		p.open[i] = req
		p.s.rec.recordPrompt(api.EventPermissionReviewed, req)
	}
}

// waitingPrompts returns the prompts still waiting for a person, oldest
// first, as last published.
func (p *prompts) waitingPrompts() []api.PermissionRequest {
	waiting := map[string]bool{}
	for _, w := range p.s.ws.PermissionsPending() {
		waiting[w.ID] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []api.PermissionRequest
	for _, req := range p.open {
		if waiting[req.ID] {
			out = append(out, req)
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
