package apiserver

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

func (s *Server) liveState() agent.LiveState {
	ls, _ := s.app.AgentCoordinator.(agent.LiveState)
	return ls
}

func (s *Server) runningCalls() []api.SubagentCallChanged {
	calls, leases := s.readRunningCalls()
	s.rec.forgetEndedCalls(leases)
	return calls
}

// readRunningCalls is runningCalls without pruning the recorder's ended
// calls, for a snapshot: only the derived publisher, which reads leases in
// order, may prune.
func (s *Server) readRunningCalls() ([]api.SubagentCallChanged, map[string]bool) {
	ls := s.liveState()
	if ls == nil {
		return nil, nil
	}
	background := map[string]bool{}
	for _, t := range s.ws.AgentRunningBackgroundTasks("") {
		background[t.CallID] = true
	}
	leases := map[string]bool{}
	var out []api.SubagentCallChanged
	for _, c := range ls.RunningCalls() {
		leases[c.CallID] = true
		call := api.SubagentCallChanged{
			CallID: c.CallID, SessionID: c.ChildSessionID, ParentID: c.ParentSessionID,
			State: string(session.SubagentCallRunning), Background: background[c.CallID],
		}
		if steers := s.ws.AgentSubagentQueuedMessages(c.ChildSessionID); len(steers) > 0 {
			call.PendingSteers = apiconv.PendingSteers(steers)
		}
		out = append(out, call)
	}
	return out, leases
}

func (s *Server) backgroundTasks() []api.BackgroundTask {
	return apiconv.BackgroundTasks(s.ws.AgentRunningBackgroundTasks(""))
}

func (s *Server) returnedSteers() []api.ReturnedSteers {
	ls := s.liveState()
	if ls == nil {
		return nil
	}
	var out []api.ReturnedSteers
	byRoot := map[string]int{}
	for _, r := range apiconv.SteersReturned(ls.PendingReturnedSteers()) {
		i, ok := byRoot[r.RootSessionID]
		if !ok {
			i = len(out)
			byRoot[r.RootSessionID] = i
			out = append(out, api.ReturnedSteers{RootSessionID: r.RootSessionID})
		}
		out[i].Items = append(out[i].Items, r)
	}
	return out
}

func (s *Server) releaseOrphanedSteers() {
	ls := s.liveState()
	if ls == nil {
		return
	}
	now := time.Now()
	released := map[string]bool{}
	for _, r := range ls.PendingReturnedSteers() {
		if r.Client != "" && !released[r.Client] && !s.clients.connected(r.Client, s.quiet, now) {
			released[r.Client] = true
			ls.ReleaseReturnedSteers(r.Client)
		}
	}
}

const jobOutputGranularity = 10 * time.Second

func (s *Server) jobs() []api.Job {
	jobs := apiconv.Jobs(shell.GetBackgroundShellManager().ListAll())
	for i := range jobs {
		jobs[i].AncestorSessionIDs = s.ws.SessionAncestors(s.ctx, jobs[i].SessionID)
		jobs[i].LastOutputAt = jobs[i].LastOutputAt.Truncate(jobOutputGranularity)
	}
	return jobs
}

func lspStates() []api.LSPState {
	states := app.GetLSPStates()
	out := make([]api.LSPState, 0, len(states))
	for _, st := range states {
		counts := st.Client.GetDiagnosticCounts()
		out = append(out, api.LSPState{
			Name: st.Name, State: lspStateName(st.State), Error: errString(st.Error), ConnectedAt: st.ConnectedAt,
			Diagnostics: api.LSPDiagnostics{Errors: counts.Error, Warnings: counts.Warning, Info: counts.Information, Hints: counts.Hint},
		})
	}
	slices.SortFunc(out, func(a, b api.LSPState) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func mcpStates() []api.MCPChanged {
	states := mcp.GetStates()
	out := make([]api.MCPChanged, 0, len(states))
	for _, st := range states {
		out = append(out, api.MCPChanged{
			Kind: mcpKind(mcp.EventStateChanged), Name: st.Name, State: st.State.String(), Error: errString(st.Error),
			Tools: st.Counts.Tools, Prompts: st.Counts.Prompts, Resources: st.Counts.Resources,
		})
	}
	slices.SortFunc(out, func(a, b api.MCPChanged) int { return strings.Compare(a.Name, b.Name) })
	return out
}

type (
	backgroundRequesterParams struct {
		SessionID string `json:"session_id"`
	}
	callRunningParams struct {
		SessionID          string `json:"session_id"`
		State              string `json:"state"`
		InstanceID         string `json:"instance_id"`
		Pid                int    `json:"pid"`
		InstanceStartToken int64  `json:"instance_start_token"`
	}
	steersAckParams struct {
		RootSessionID string   `json:"root_session_id"`
		IDs           []string `json:"ids"`
	}
	reloadParams struct {
		Confirmed bool `json:"confirmed"`
	}
)

func (s *Server) entityMethods() map[string]method {
	return map[string]method{
		"instance.get":            {fn: handle(s.instanceGet), agentAllowed: true},
		"background.requester":    {fn: handle(s.backgroundRequester), agentAllowed: true},
		"subagent_call.running":   {fn: handle(s.callRunning), agentAllowed: true},
		"steers.ack":              {fn: handle(s.steersAck), mutates: true},
		"instance.reload_preview": {fn: handle(s.reloadPreview)},
		"instance.reload":         {fn: handle(s.reload), mutates: true},
	}
}

func (s *Server) instanceGet(context.Context, *callContext, empty) (api.InstanceState, error) {
	return s.instance(), nil
}

func (s *Server) backgroundRequester(_ context.Context, _ *callContext, p backgroundRequesterParams) (string, error) {
	return s.ws.AgentBackgroundRequester(p.SessionID), nil
}

func (s *Server) callRunning(_ context.Context, _ *callContext, p callRunningParams) (bool, error) {
	return s.ws.AgentCallRunning(session.SubagentCall{
		SessionID: p.SessionID, State: session.SubagentCallState(p.State),
		InstanceID: p.InstanceID, Pid: p.Pid, InstanceStartToken: p.InstanceStartToken,
	}), nil
}

func (s *Server) steersAck(_ context.Context, call *callContext, p steersAckParams) ([]api.SteersReturned, error) {
	ls := s.liveState()
	if ls == nil || len(p.IDs) == 0 {
		return []api.SteersReturned{}, nil
	}
	taken := apiconv.SteersReturned(ls.AckReturnedSteers(p.RootSessionID, call.client, p.IDs))
	s.derived.poke(0)
	return taken, nil
}

func (s *Server) reloadPreview(context.Context, *callContext, empty) (api.ReloadPreview, error) {
	preview := api.ReloadPreview{PreflightOK: true, QueuedBySession: map[string][]api.QueuedItem{}}
	for id, items := range s.ws.AgentQueuedItemsBySession() {
		preview.QueuedBySession[id] = apiconv.QueuedItems(items)
	}
	preview.JobsToKill = apiconv.Jobs(s.ws.RunningJobs())
	return preview, nil
}

func (s *Server) reload(context.Context, *callContext, reloadParams) (empty, error) {
	return empty{}, &api.Error{Reason: api.ReasonNotImplemented, Message: "restarting a serving instance from a client waits for the drain in plans/design-2026-12-17-serve-upgrades.md"}
}
