package apiserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// liveState returns the coordinator's live state, or nil without a
// coordinator. A coordinator that can't report it is logged once, since
// running calls and steers then go unpublished.
func (s *Server) liveState() agent.LiveState {
	c := s.app.AgentCoordinator
	if c == nil {
		return nil
	}
	ls, ok := c.(agent.LiveState)
	if !ok {
		s.noLiveState.Do(func() {
			slog.Error("The coordinator can't report live state; running calls and steers won't be published", "coordinator", fmt.Sprintf("%T", c))
		})
	}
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
			PendingSteers: apiconv.PendingSteers(s.ws.AgentSubagentQueuedMessages(c.ChildSessionID)),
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
	for _, r := range ls.PendingReturnedSteers() {
		if r.Client != agent.LocalClient && !s.clients.connected(r.Client, s.quiet, now) {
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
	out := []api.LSPState{}
	for _, st := range states {
		counts := st.Client.GetDiagnosticCounts()
		out = append(out, api.LSPState{
			Name: st.Name, State: apiconv.LSPStateName(st.State), Error: errString(st.Error), ConnectedAt: st.ConnectedAt,
			Diagnostics: api.LSPDiagnostics{Errors: counts.Error, Warnings: counts.Warning, Info: counts.Information, Hints: counts.Hint},
		})
	}
	slices.SortFunc(out, func(a, b api.LSPState) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func mcpStates() []api.MCPChanged {
	states := mcp.GetStates()
	out := []api.MCPChanged{}
	for _, st := range states {
		out = append(out, mcpChanged(mcp.EventStateChanged, st.Name, st.State, st.Error, st.Counts))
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
	jobIDsParams struct {
		IDs []string `json:"ids"`
	}
	instanceStopParams struct {
		Confirmed bool `json:"confirmed"`
	}
	steersAckParams struct {
		RootSessionID string   `json:"root_session_id"`
		IDs           []string `json:"ids"`
	}
)

func (s *Server) entityMethods() map[string]method {
	return map[string]method{
		"instance.get":            {fn: handle(s.instanceGet), agentAllowed: true},
		"background.requester":    {fn: handle(s.backgroundRequester), agentAllowed: true},
		"subagent_call.running":   {fn: handle(s.callRunning), agentAllowed: true},
		"steers.ack":              {fn: handle(s.steersAck), mutates: true},
		"instance.reload_preview": {fn: handle(s.reloadPreview)},
		"instance.stop":           {fn: handle(s.instanceStop)},
		"job.keep":                {fn: handle(s.jobKeep), mutates: true},
		"job.kill":                {fn: handle(s.jobKill), mutates: true},
		"instance.reload":         {fn: handle(s.instanceReload), mutates: true},
	}
}

type instanceReloadParams struct {
	// Confirmed says the person agreed to what instance.reload_preview
	// showed.
	Confirmed bool `json:"confirmed"`
}

// instanceReload starts a host's restart in place once its new binary
// passes preflight. The restart runs on after the call returns.
func (s *Server) instanceReload(ctx context.Context, _ *callContext, p instanceReloadParams) (empty, error) {
	if s.onReload == nil {
		return empty{}, &api.Error{Reason: api.ReasonNotImplemented, Message: "only a host restarts through instance.reload; this window reloads itself"}
	}
	if !p.Confirmed {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: "instance.reload needs confirmed: true, once the person has agreed to what instance.reload_preview showed"}
	}
	return empty{}, s.onReload(ctx)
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
	if call.client == "" {
		return nil, &api.Error{Reason: api.ReasonBadRequest, Message: "acking returned steers needs a client ID: only their sender takes them"}
	}
	ls := s.liveState()
	if ls == nil {
		return []api.SteersReturned{}, nil
	}
	taken := apiconv.SteersReturned(ls.AckReturnedSteers(p.RootSessionID, call.client, p.IDs))
	s.derived.poke(0)
	return taken, nil
}

func (s *Server) reloadPreview(context.Context, *callContext, empty) (api.ReloadPreview, error) {
	preview := api.ReloadPreview{QueuedBySession: map[string][]api.QueuedItem{}}
	for id, items := range s.ws.AgentQueuedItemsBySession() {
		preview.QueuedBySession[id] = apiconv.QueuedItems(items)
	}
	preview.JobsToKill = apiconv.Jobs(s.ws.RunningJobs())
	for _, b := range s.turns.busyStates() {
		if b.Busy {
			preview.TurnsToStop = append(preview.TurnsToStop, b.SessionID)
		}
	}
	return preview, nil
}

// instanceStop asks a host to stop as an idle one does: it drains, which
// kills the shell jobs instance.reload_preview lists, and exits.
func (s *Server) instanceStop(_ context.Context, _ *callContext, p instanceStopParams) (empty, error) {
	if s.onStop == nil {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: "only a host stops this way; quit the window instead"}
	}
	if !p.Confirmed {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: "stopping kills the host's shell jobs: list them with instance.reload_preview, then send confirmed: true"}
	}
	s.onStop()
	return empty{}, nil
}

// jobKeep keeps shell jobs running after the host's last window quits:
// they keep the host up until they end, rather than ending with its idle
// stop.
func (s *Server) jobKeep(_ context.Context, _ *callContext, p jobIDsParams) (empty, error) {
	s.app.KeepJobs(p.IDs)
	return empty{}, nil
}

// jobKill kills shell jobs, as quitting the host's last window and
// choosing to stop them does.
func (s *Server) jobKill(_ context.Context, _ *callContext, p jobIDsParams) (empty, error) {
	mgr := shell.GetBackgroundShellManager()
	var errs []error
	for _, id := range p.IDs {
		if err := mgr.Kill(id); err != nil {
			errs = append(errs, fmt.Errorf("kill job %s: %w", id, err))
		}
	}
	return empty{}, errors.Join(errs...)
}

// SetUpdateReady publishes buildID as an installed binary waiting for the
// host to restart onto it, or withdraws it when buildID is "".
func (s *Server) SetUpdateReady(buildID string) {
	s.updateReady.Store(&buildID)
	s.derived.poke(0)
}

// updateReadyState is the update waiting for a restart, with the shell
// jobs running now, or nil for none.
func (s *Server) updateReadyState() *api.UpdateReady {
	id := s.updateReady.Load()
	if id == nil || *id == "" {
		return nil
	}
	return &api.UpdateReady{BuildID: *id, Jobs: apiconv.Jobs(s.ws.RunningJobs())}
}

// SetUpdateFailed publishes buildID as an installed binary the host
// couldn't restart onto, and why, or withdraws it when buildID is "".
func (s *Server) SetUpdateFailed(buildID, reason string) {
	var failed *api.UpdateFailed
	if buildID != "" {
		failed = &api.UpdateFailed{BuildID: buildID, Reason: reason}
	}
	s.updateFailed.Store(failed)
	s.derived.poke(0)
}
