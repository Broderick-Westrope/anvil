package apiserver

import (
	"log/slog"
	"slices"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
)

const endpointDebounce = 250 * time.Millisecond

func (s *Server) observeLiveSessions() {
	s.app.OnCoordinator(func(c agent.Coordinator) {
		if o, ok := c.(agent.ClaimObservable); ok {
			o.SetClaimObserver(s.pokeLive)
		}
		s.pokeLive()
	})
}

func (s *Server) pokeLive() {
	select {
	case s.liveChanged <- struct{}{}:
	default:
	}
}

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
