package apiserver

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// observeState records the state that has no events of its own: each
// session's queue and the permission modes. The observers run after the
// source has unlocked, so reading the current value here sees the change.
func (s *Server) observeState() {
	if m, ok := s.app.Permissions.(permission.ModesObservable); ok {
		m.SetModesObserver(func() {
			s.rec.record(api.EventModesChanged, api.ClassState, api.ScopeGlobal, "modes", s.modes())
		})
	}
	s.app.OnCoordinator(func(c agent.Coordinator) {
		if q, ok := c.(agent.QueueObservable); ok {
			q.SetQueueObserver(func(sessionID string) {
				s.rec.record(api.EventQueueChanged, api.ClassState, api.SessionScope(sessionID), "queue:"+sessionID, s.queue(sessionID))
				s.derived.poke(0)
			})
		}
		if t, ok := c.(agent.TurnObservable); ok {
			t.SetTurnObserver(s.turns.observe)
		}
		if st, ok := c.(agent.StepObservable); ok {
			st.SetStepObserver(s.turns.step)
		}
	})
}

// snapshot returns the current state of each scope.
func (s *Server) snapshot(scopes scopeSet) map[string]api.ScopeSnapshot {
	out := map[string]api.ScopeSnapshot{}
	for _, scope := range scopes {
		switch {
		case scope == api.ScopeGlobal:
			info := s.info()
			modes := s.modes()
			inst := s.instance()
			snap := api.ScopeSnapshot{
				Info: &info, Modes: &modes, Instance: &inst,
				BackgroundTasks: s.backgroundTasks(),
			}
			if waiting := s.prompts.waitingPrompts(); len(waiting) > 0 {
				snap.PendingPermission = &waiting[0]
				snap.PendingPermissions = waiting
			}
			if chief := s.ws.ChiefSessionID(); chief != "" {
				leads, err := s.listLeads(s.ctx, chief, false, 0)
				if err != nil {
					slog.Warn("Failed to read the chief's leads for a snapshot", "error", err)
				} else {
					snap.Leads = leads
				}
				snap.Asks = s.chiefAsks(chief)
			}
			out[scope] = snap
		case scope == api.ScopeProject:
			cfg := s.configProjection()
			snap := api.ScopeSnapshot{
				Jobs: s.jobs(), LSP: lspStates(), MCP: mcpStates(), Skills: apiconv.SkillStates(s.ws.Skills().States),
				Config: &cfg,
			}
			commands, err := s.commands()
			if err != nil {
				slog.Warn("Failed to list commands for a snapshot", "error", err)
			} else {
				snap.Commands = commands
			}
			out[scope] = snap
		case scope == api.ScopeSessionPrefix+"*":
			out[scope] = api.ScopeSnapshot{
				BusyStates: s.turns.busyStates(), SubagentCalls: s.stampedCalls(func(api.SubagentCallChanged) bool { return true }),
				ReturnedSteers: s.returnedSteers(),
			}
		case strings.HasPrefix(scope, api.ScopeSessionPrefix):
			id := strings.TrimPrefix(scope, api.ScopeSessionPrefix)
			busy := s.turns.busyState(id)
			busy.Busy = s.ws.AgentIsSessionBusy(id)
			snap := api.ScopeSnapshot{BusyState: &busy}
			if sess, err := s.ws.GetSession(s.ctx, id); err == nil {
				wire := apiconv.Session(sess)
				snap.Session = &wire
			}
			q := s.queue(id)
			snap.Queue = &q
			snap.SubagentCalls = s.stampedCalls(func(c api.SubagentCallChanged) bool { return c.ParentID == id })
			for _, r := range s.returnedSteers() {
				if r.RootSessionID == id {
					snap.ReturnedSteers = append(snap.ReturnedSteers, r)
				}
			}
			out[scope] = snap
		}
	}
	s.derived.noteShown(out)
	return out
}

func (s *Server) chiefAsks(chief string) []api.Question {
	asks, err := s.app.Sessions.ListChiefAsks(s.ctx, chief)
	if err != nil {
		slog.Warn("Failed to read the chief's asks for a snapshot", "error", err)
		return nil
	}
	var out []api.Question
	for _, q := range asks {
		out = append(out, apiconv.Question(q))
	}
	return out
}

func (s *Server) forgetClient(client string) {
	s.app.ForgetClient(client)
	s.pokeLive()
	s.prompts.poke()
}

type presenceParams struct {
	SessionID  string `json:"session_id"`
	Open       bool   `json:"open"`
	HasDraft   bool   `json:"has_draft"`
	Navigating bool   `json:"navigating"`
	// Focused is null when the client can't tell.
	Focused   *bool  `json:"focused"`
	HerdrTab  string `json:"herdr_tab_id"`
	HerdrPane string `json:"herdr_pane_id"`
}

// clientPresence records what a client shows of a session, which decides
// whether background results may wake it.
func (s *Server) clientPresence(_ context.Context, call *callContext, p presenceParams) (empty, error) {
	if call.client == "" || call.client == app.LocalClientID {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: "presence needs a client ID of its own"}
	}
	s.noteInput()
	s.app.SetClientPresence(call.client, p.SessionID, app.Presence{
		Open: p.Open, HasDraft: p.HasDraft, Navigating: p.Navigating, Focused: p.Focused,
		HerdrTab: p.HerdrTab, HerdrPane: p.HerdrPane,
	})
	s.pokeLive()
	s.prompts.poke()
	return empty{}, nil
}

func (s *Server) stampedCalls(keep func(api.SubagentCallChanged) bool) []api.SubagentCallChanged {
	now := time.Now().UnixMilli()
	var out []api.SubagentCallChanged
	calls, _ := s.readRunningCalls()
	for _, c := range calls {
		if keep(c) && !s.rec.callEnded(c.CallID) {
			c.UpdatedAt = now
			out = append(out, c)
		}
	}
	return out
}
