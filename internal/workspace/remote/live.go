package remote

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	mcptools "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// liveState is the server's in-memory state as the stream last said: what
// the TUI reads while drawing. Guarded by Workspace.mu.
type liveState struct {
	instance    api.InstanceState
	calls       map[string]api.SubagentCallChanged
	background  map[string]api.BackgroundTask
	returned    map[string]api.ReturnedSteers
	jobs        map[string]api.Job
	lsp         map[string]api.LSPState
	mcp         map[string]api.MCPChanged
	summarizing map[string]bool
}

func newLiveState() liveState {
	return liveState{
		calls: map[string]api.SubagentCallChanged{}, background: map[string]api.BackgroundTask{},
		returned: map[string]api.ReturnedSteers{}, jobs: map[string]api.Job{},
		lsp: map[string]api.LSPState{}, mcp: map[string]api.MCPChanged{}, summarizing: map[string]bool{},
	}
}

func (l *liveState) applySnapshot(s api.ScopeSnapshot) {
	if s.Instance != nil {
		l.instance = *s.Instance
	}
	for _, c := range s.SubagentCalls {
		l.setCall(c)
	}
	for _, t := range s.BackgroundTasks {
		l.background[t.CallID] = t
	}
	for _, r := range s.ReturnedSteers {
		l.returned[r.RootSessionID] = r
	}
	for _, j := range s.Jobs {
		l.jobs[j.ID] = j
	}
	for _, st := range s.LSP {
		l.lsp[st.Name] = st
	}
	for _, st := range s.MCP {
		l.mcp[st.Name] = st
	}
}

// setCall keeps c unless the store holds a newer copy of the call.
func (l *liveState) setCall(c api.SubagentCallChanged) {
	if prev, ok := l.calls[c.CallID]; ok && prev.UpdatedAt > c.UpdatedAt {
		return
	}
	l.calls[c.CallID] = c
}

// applyLive updates the live state from an event it holds, reporting
// whether it handled it. Task call, MCP and branch summary events also go
// on to the TUI.
func (w *Workspace) applyLive(ev api.Event) ([]tea.Msg, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	l := &w.live
	switch ev.Type {
	case api.EventInstanceChanged:
		_ = json.Unmarshal(ev.Data, &l.instance)
		return nil, true
	case api.EventBackgroundTaskChanged:
		var t api.BackgroundTask
		if json.Unmarshal(ev.Data, &t) == nil {
			if t.Removed {
				delete(l.background, t.CallID)
			} else {
				l.background[t.CallID] = t
			}
		}
		return nil, true
	case api.EventReturnedSteersChanged:
		var r api.ReturnedSteers
		if json.Unmarshal(ev.Data, &r) == nil {
			l.returned[r.RootSessionID] = r
		}
		return nil, true
	case api.EventJobChanged:
		var j api.Job
		if json.Unmarshal(ev.Data, &j) == nil {
			if j.Removed {
				delete(l.jobs, j.ID)
			} else {
				l.jobs[j.ID] = j
			}
		}
		return nil, true
	case api.EventLSPChanged:
		var st api.LSPState
		if json.Unmarshal(ev.Data, &st) == nil {
			l.lsp[st.Name] = st
		}
		return nil, true
	case api.EventSubagentCallChanged:
		var c api.SubagentCallChanged
		if json.Unmarshal(ev.Data, &c) == nil {
			l.setCall(c)
		}
	case api.EventMCPChanged:
		var st api.MCPChanged
		if json.Unmarshal(ev.Data, &st) == nil {
			l.mcp[st.Name] = st
		}
	case api.EventBranchSummaryChanged:
		var b api.BranchSummaryChanged
		if json.Unmarshal(ev.Data, &b) == nil {
			l.summarizing[b.SessionID] = b.State == "running"
		}
	}
	return nil, false
}

// runningCall returns the running call in childSessionID, if the stream
// said one runs.
func (l *liveState) runningCall(childSessionID string) (api.SubagentCallChanged, bool) {
	for _, c := range l.calls {
		if c.SessionID == childSessionID && c.State == string(session.SubagentCallRunning) {
			return c, true
		}
	}
	return api.SubagentCallChanged{}, false
}

func (w *Workspace) AgentIsBusy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.instance.Busy
}

func (w *Workspace) AgentIsForegroundBusy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.instance.ForegroundBusy
}

func (w *Workspace) AgentIsReady() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.instance.Ready
}

func (w *Workspace) DiagramsEnabled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.instance.DiagramsEnabled
}

func (w *Workspace) AgentModel() workspace.AgentModel {
	w.mu.Lock()
	raw := w.live.instance.Model
	w.mu.Unlock()
	var m workspace.AgentModel
	_ = json.Unmarshal(raw, &m)
	return m
}

func (w *Workspace) AgentQueuedPromptsTotal() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.instance.QueuedTotal
}

func (w *Workspace) AgentQueuedItemsBySession() map[string][]agent.QueuedItem {
	var preview api.ReloadPreview
	if _, err := w.c.Call(context.Background(), "instance.reload_preview", nil, &preview); err != nil {
		return nil
	}
	out := make(map[string][]agent.QueuedItem, len(preview.QueuedBySession))
	for id, items := range preview.QueuedBySession {
		out[id] = apiconv.FromQueuedItems(items)
	}
	return out
}

func (w *Workspace) AgentSubagentRunning(childSessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.live.runningCall(childSessionID)
	return ok
}

func (w *Workspace) AgentSubagentQueuedMessages(childSessionID string) []agent.PendingSteer {
	w.mu.Lock()
	defer w.mu.Unlock()
	c, ok := w.live.runningCall(childSessionID)
	if !ok || len(c.PendingSteers) == 0 {
		return nil
	}
	return apiconv.FromPendingSteers(c.PendingSteers)
}

func (w *Workspace) AgentCallRunning(call session.SubagentCall) bool {
	var running bool
	_, err := w.c.Call(context.Background(), "subagent_call.running", map[string]any{
		"session_id": call.SessionID, "state": string(call.State), "instance_id": call.InstanceID,
		"pid": call.Pid, "instance_start_token": call.InstanceStartToken,
	}, &running)
	return err == nil && running
}

func (w *Workspace) AgentRunningBackgroundTasks(parentSessionID string) []agent.BackgroundTask {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []agent.BackgroundTask
	for _, t := range w.live.background {
		if parentSessionID == "" || t.ParentSessionID == parentSessionID {
			out = append(out, apiconv.FromBackgroundTask(t))
		}
	}
	slices.SortFunc(out, func(a, b agent.BackgroundTask) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

func (w *Workspace) AgentBackgroundRequester(sessionID string) string {
	var requester string
	if _, err := w.c.Call(context.Background(), "background.requester", map[string]any{"session_id": sessionID}, &requester); err != nil {
		return ""
	}
	return requester
}

// AgentInterruptBackgroundTasks and AgentPause belong to the serving
// process's restart drain; an attached window reloading reloads only
// itself, so there is nothing to stop.
func (w *Workspace) AgentInterruptBackgroundTasks(context.Context) func() { return func() {} }

func (w *Workspace) AgentPause(context.Context, time.Duration) (func(), error) { return func() {}, nil }

// AgentTakeReturnedSteers takes the root's returned steers this client
// sent, by ID, so it never takes another window's.
func (w *Workspace) AgentTakeReturnedSteers(rootSessionID string) []agent.SubagentSteersReturned {
	w.mu.Lock()
	var ids []string
	for _, r := range w.live.returned[rootSessionID].Items {
		if r.ID != "" && r.Client == w.c.ID {
			ids = append(ids, r.ID)
		}
	}
	w.mu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	var taken []api.SteersReturned
	if err := w.call(context.Background(), "steers.ack", map[string]any{"root_session_id": rootSessionID, "ids": ids}, &taken); err != nil {
		return nil
	}
	return apiconv.FromSteersReturned(taken)
}

func (w *Workspace) AgentBranchSummaryRunning(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.summarizing[sessionID]
}

func (w *Workspace) LSPGetStates() map[string]workspace.LSPClientInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]workspace.LSPClientInfo, len(w.live.lsp))
	for name, st := range w.live.lsp {
		d := st.Diagnostics
		out[name] = workspace.LSPClientInfo{
			Name: st.Name, State: apiconv.FromLSPStateName(st.State), Error: errorOf(st.Error),
			DiagnosticCount: d.Errors + d.Warnings + d.Info + d.Hints, ConnectedAt: st.ConnectedAt,
		}
	}
	return out
}

func (w *Workspace) LSPGetDiagnosticCounts(name string) lsp.DiagnosticCounts {
	w.mu.Lock()
	defer w.mu.Unlock()
	d := w.live.lsp[name].Diagnostics
	return lsp.DiagnosticCounts{Error: d.Errors, Warning: d.Warnings, Information: d.Info, Hint: d.Hints}
}

// ListSessionJobs returns the jobs sessionID or a session below it
// started.
func (w *Workspace) ListSessionJobs(sessionID string) []shell.JobInfo {
	return w.filterJobs(func(j api.Job) bool {
		return j.SessionID == sessionID || slices.Contains(j.AncestorSessionIDs, sessionID)
	})
}

func (w *Workspace) RunningJobs() []shell.JobInfo {
	return w.filterJobs(func(j api.Job) bool { return !j.Done })
}

func (w *Workspace) filterJobs(keep func(api.Job) bool) []shell.JobInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []shell.JobInfo
	for _, j := range w.live.jobs {
		if keep(j) {
			out = append(out, apiconv.FromJob(j))
		}
	}
	slices.SortFunc(out, func(a, b shell.JobInfo) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (w *Workspace) MCPGetStates() map[string]mcptools.ClientInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]mcptools.ClientInfo, len(w.live.mcp))
	for name, st := range w.live.mcp {
		state := mcpStates[st.State]
		out[name] = mcptools.ClientInfo{
			Name: st.Name, State: state, Error: errorOf(st.Error),
			Counts:    mcptools.Counts{Tools: st.Tools, Prompts: st.Prompts, Resources: st.Resources},
			NeedsAuth: st.Kind == "needs_auth",
		}
	}
	return out
}
