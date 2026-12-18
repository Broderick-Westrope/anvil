package apiserver

import (
	"log/slog"
	"slices"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
)

// endpointDebounce is the least time between two rewrites of a host's
// endpoint file for changes to its live sessions.
const endpointDebounce = 250 * time.Millisecond

// observeLiveSessions pokes liveChanged whenever a runner claim changes.
// The recorder pokes it for permission prompts, and the presence handlers
// for clients.
func (s *Server) observeLiveSessions() {
	s.app.OnCoordinator(func(c agent.Coordinator) {
		if o, ok := c.(agent.ClaimObservable); ok {
			o.SetClaimObserver(s.pokeLive)
		}
		s.pokeLive()
	})
}

// pokeLive says liveSessions may have changed. It never blocks.
func (s *Server) pokeLive() {
	select {
	case s.liveChanged <- struct{}{}:
	default:
	}
}

// liveSessions returns, sorted, the sessions with live state in this
// process: a runner claim it holds, a pending permission prompt, or a
// client viewing it.
func (s *Server) liveSessions() []string {
	ids := s.app.ViewedSessions()
	for _, p := range s.ws.PermissionsPending() {
		ids = append(ids, p.SessionID)
	}
	if c, ok := s.app.AgentCoordinator.(agent.ClaimObservable); ok {
		ids = append(ids, c.ClaimedSessions()...)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// keepEndpoint rewrites ep's endpoint file in dir whenever liveSessions
// changes, and tells onPanes, when set, of each change to the viewers'
// Herdr panes, at most once per endpointDebounce, until stop closes. A
// state from states is written at once.
func (s *Server) keepEndpoint(dir string, ep api.Endpoint, onPanes func([]string), states <-chan api.HostState, stop <-chan struct{}) {
	var panes []string
	var debounce <-chan time.Time
	for {
		live := s.liveChanged
		if debounce != nil {
			live = nil
		}
		select {
		case <-stop:
			return
		case state := <-states:
			ep.State = state
			if err := hosts.WriteEndpoint(dir, ep); err != nil {
				slog.Warn("Failed to write the host's state to its endpoint file", "state", state, "error", err)
			}
		case <-debounce:
			debounce = nil
		case <-live:
			if onPanes != nil {
				if now := s.app.HerdrPanes(); !slices.Equal(now, panes) {
					panes = now
					onPanes(panes)
				}
			}
			if ids := s.liveSessions(); !slices.Equal(ids, ep.SessionIDs) {
				ep.SessionIDs = ids
				if err := hosts.WriteEndpoint(dir, ep); err != nil {
					slog.Warn("Failed to rewrite the host's endpoint file with its live sessions", "error", err)
				}
			}
			debounce = time.After(endpointDebounce)
		}
	}
}
