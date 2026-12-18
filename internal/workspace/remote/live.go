package remote

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	mcptools "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/update"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type liveState struct {
	instance api.InstanceState
	calls    map[string]api.SubagentCallChanged
	// running indexes the running call by child session.
	running     map[string]string
	background  map[string]api.BackgroundTask
	returned    map[string]api.ReturnedSteers
	jobs        map[string]api.Job
	lsp         map[string]api.LSPState
	mcp         map[string]api.MCPChanged
	summarizing map[string]bool
	// toldReady and toldRelease are the update news the TUI was last
	// told: the ready update's build and jobs, and the newer release.
	toldReady, toldRelease string
	// toldFailed is the failed update the TUI was last told of, or nil.
	toldFailed *api.UpdateFailed
}

func newLiveState() liveState {
	return liveState{
		calls: map[string]api.SubagentCallChanged{}, running: map[string]string{}, background: map[string]api.BackgroundTask{},
		returned: map[string]api.ReturnedSteers{}, jobs: map[string]api.Job{},
		lsp: map[string]api.LSPState{}, mcp: map[string]api.MCPChanged{}, summarizing: map[string]bool{},
	}
}

// applySnapshot replaces what scope's snapshot carries: a snapshot after a
// resync drops entities that ended while the stream was away.
func (l *liveState) applySnapshot(scope string, s api.ScopeSnapshot) {
	switch scope {
	case api.ScopeGlobal:
		clear(l.background)
	case api.ScopeProject:
		clear(l.jobs)
		clear(l.lsp)
		clear(l.mcp)
	case api.ScopeSessionPrefix + "*":
		clear(l.calls)
		clear(l.running)
		clear(l.returned)
	}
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

func (l *liveState) setCall(c api.SubagentCallChanged) {
	if prev, ok := l.calls[c.CallID]; ok && prev.UpdatedAt > c.UpdatedAt {
		return
	}
	l.calls[c.CallID] = c
	if c.State == string(session.SubagentCallRunning) {
		l.running[c.SessionID] = c.CallID
	} else if l.running[c.SessionID] == c.CallID {
		delete(l.running, c.SessionID)
	}
}

func (w *Workspace) applyLive(ev api.Event) ([]tea.Msg, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	l := &w.live
	switch ev.Type {
	case api.EventInstanceChanged:
		// Decoded fresh: decoding into the held state would keep fields
		// the new copy omits, such as the last model's reasoning effort.
		var inst api.InstanceState
		if json.Unmarshal(ev.Data, &inst) != nil {
			return nil, true
		}
		l.instance = inst
		return append([]tea.Msg{instanceChanged()}, l.updateNews(w.info.Version)...), true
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
		if json.Unmarshal(ev.Data, &r) != nil {
			return nil, true
		}
		l.returned[r.RootSessionID] = r
		w.forgetAckedSteers()
		// The steers.returned nudge may have come before this state, so the
		// TUI is nudged again once this client's steers are here to take.
		for _, item := range r.Items {
			if item.Client == w.c.ID {
				return []tea.Msg{pubsub.Event[agent.SubagentSteersReturned]{
					Type: pubsub.CreatedEvent, Payload: agent.SubagentSteersReturned{RootSessionID: r.RootSessionID},
				}}, true
			}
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
		if json.Unmarshal(ev.Data, &st) != nil {
			return nil, true
		}
		l.lsp[st.Name] = st
		info := lspClientInfo(st)
		return []tea.Msg{pubsub.Event[app.LSPEvent]{Type: pubsub.UpdatedEvent, Payload: app.LSPEvent{
			Type: app.LSPEventStateChanged, Name: info.Name, State: info.State, Error: info.Error,
			DiagnosticCount: info.DiagnosticCount,
		}}}, true
	case api.EventSubagentCallChanged:
		var c api.SubagentCallChanged
		if json.Unmarshal(ev.Data, &c) == nil {
			l.setCall(c)
		}
	case api.EventMCPChanged:
		var st api.MCPChanged
		if json.Unmarshal(ev.Data, &st) != nil {
			return nil, true
		}
		l.mcp[st.Name] = st
		return []tea.Msg{mcpStateChanged(st.Name)}, true
	case api.EventBranchSummaryChanged:
		var b api.BranchSummaryChanged
		if json.Unmarshal(ev.Data, &b) == nil {
			l.summarizing[b.SessionID] = b.State == "running"
		}
	}
	return nil, false
}

func (l *liveState) runningCall(childSessionID string) (api.SubagentCallChanged, bool) {
	id, ok := l.running[childSessionID]
	if !ok {
		return api.SubagentCallChanged{}, false
	}
	return l.calls[id], true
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
	m := w.live.instance.Model
	w.mu.Unlock()
	return apiconv.FromAgentModel(m)
}

func (w *Workspace) AgentQueuedPromptsTotal() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.instance.QueuedTotal
}

func (w *Workspace) AgentQueuedItemsBySession() map[string][]agent.QueuedItem {
	var preview api.ReloadPreview
	if err := w.read("instance.reload_preview", nil, &preview); err != nil {
		slog.Warn("Failed to read the attached instance's queues", "error", err)
		return nil
	}
	out := make(map[string][]agent.QueuedItem)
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
	if !ok {
		return nil
	}
	return apiconv.FromPendingSteers(c.PendingSteers)
}

func (w *Workspace) AgentCallRunning(call session.SubagentCall) bool {
	var running bool
	err := w.read("subagent_call.running", map[string]any{
		"session_id": call.SessionID, "state": string(call.State), "instance_id": call.InstanceID,
		"pid": call.Pid, "instance_start_token": call.InstanceStartToken,
	}, &running)
	if err != nil {
		slog.Warn("Failed to ask whether a task call runs", "call", call.ID, "error", err)
		return false
	}
	return running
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
	if err := w.read("background.requester", map[string]any{"session_id": sessionID}, &requester); err != nil {
		slog.Warn("Failed to ask which background call a session works for", "session", sessionID, "error", err)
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
// sent, by ID, so it never takes another window's. It hands back the copies
// the stream delivered before acking them, so a lost ack response can't
// lose the text; an ID it already handed back is only acked again.
func (w *Workspace) AgentTakeReturnedSteers(rootSessionID string) []agent.SubagentSteersReturned {
	w.mu.Lock()
	var ids []string
	var fresh []api.SteersReturned
	for _, r := range w.live.returned[rootSessionID].Items {
		if r.ID == "" || r.Client != w.c.ID {
			continue
		}
		ids = append(ids, r.ID)
		if _, ok := w.takenSteers[r.ID]; !ok {
			w.takenSteers[r.ID] = struct{}{}
			fresh = append(fresh, r)
		}
	}
	w.mu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	if err := w.call(context.Background(), "steers.ack", map[string]any{"root_session_id": rootSessionID, "ids": ids}, nil); err != nil {
		slog.Warn("Failed to ack returned steers; acking again on the next take", "root", rootSessionID, "error", err)
	}
	return apiconv.FromSteersReturned(fresh)
}

func (w *Workspace) AgentBranchSummaryRunning(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live.summarizing[sessionID]
}

func (w *Workspace) LSPGetStates() map[string]workspace.LSPClientInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]workspace.LSPClientInfo)
	for name, st := range w.live.lsp {
		out[name] = lspClientInfo(st)
	}
	return out
}

func lspClientInfo(st api.LSPState) workspace.LSPClientInfo {
	d := st.Diagnostics
	return workspace.LSPClientInfo{
		Name: st.Name, State: apiconv.FromLSPStateName(st.State), Error: errorOf(st.Error),
		DiagnosticCount: d.Errors + d.Warnings + d.Info + d.Hints, ConnectedAt: st.ConnectedAt,
	}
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
	out := make(map[string]mcptools.ClientInfo)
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

// forgetAckedSteers drops taken steers the server no longer holds. Called
// with w.mu held.
func (w *Workspace) forgetAckedSteers() {
	held := map[string]struct{}{}
	for _, r := range w.live.returned {
		for _, item := range r.Items {
			held[item.ID] = struct{}{}
		}
	}
	for id := range w.takenSteers {
		if _, ok := held[id]; !ok {
			delete(w.takenSteers, id)
		}
	}
}

// mcpStateChanged is the message the in-process TUI hears when an MCP
// server's state changes; the TUI re-reads every state on it.
func mcpStateChanged(name string) tea.Msg {
	return pubsub.Event[mcptools.Event]{Type: pubsub.UpdatedEvent, Payload: mcptools.Event{Type: mcptools.EventStateChanged, Name: name}}
}

// hostReloadTimeout bounds instance.reload, which answers once the host
// has run the new binary's preflight.
const hostReloadTimeout = 45 * time.Second

// ReloadsHost reports true: an attached window's /reload-instance restarts
// the instance it is attached to.
func (w *Workspace) ReloadsHost() bool { return true }

// HostReload asks the instance to restart in place on its new binary,
// confirmed (instance.reload). It returns once the host has checked the
// binary and started its drain; a host that refuses says why in an
// *api.Error, such as preflight_failed, or not_implemented for a window
// that reloads itself.
func (w *Workspace) HostReload(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, hostReloadTimeout)
	defer cancel()
	_, err := w.c.Call(ctx, "instance.reload", map[string]any{"confirmed": true}, nil)
	return err
}

// AgentDrain refuses: an attached window restarts its host with
// HostReload, and the host drains itself.
func (w *Workspace) AgentDrain(context.Context) (func(), error) {
	return func() {}, errors.New("an attached window restarts its host rather than draining")
}

// HostUpdateReady says the host has a newer binary installed, waiting
// for a restart that would kill Ready's jobs; a nil Ready withdraws it.
type HostUpdateReady struct {
	Ready *api.UpdateReady
}

// HostUpdateFailed says the host couldn't restart onto an installed binary,
// and why; a nil Failed withdraws it.
type HostUpdateFailed struct {
	Failed *api.UpdateFailed
}

// updateNews returns the update news in the instance that the TUI hasn't
// been told: an update ready or withdrawn, or a newer release of the
// host's hostVersion.
func (l *liveState) updateNews(hostVersion string) []tea.Msg {
	var out []tea.Msg
	ready := l.instance.UpdateReady
	if key := updateReadyKey(ready); key != l.toldReady {
		l.toldReady = key
		out = append(out, HostUpdateReady{Ready: ready})
	}
	if failed := l.instance.UpdateFailed; !sameFailure(failed, l.toldFailed) {
		l.toldFailed = failed
		out = append(out, HostUpdateFailed{Failed: failed})
	}
	if r := l.instance.UpdateAvailable; r != nil && r.Version != l.toldRelease {
		l.toldRelease = r.Version
		info := update.Info{Current: hostVersion, Latest: r.Version}
		out = append(out, app.UpdateAvailableMsg{CurrentVersion: hostVersion, LatestVersion: r.Version, IsDevelopment: info.IsDevelopment()})
	}
	return out
}

func sameFailure(a, b *api.UpdateFailed) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// updateReadyKey identifies a ready update by its build and the jobs it
// would kill, "" for none.
func updateReadyKey(r *api.UpdateReady) string {
	if r == nil {
		return ""
	}
	ids := []string{r.BuildID}
	for _, j := range r.Jobs {
		ids = append(ids, j.ID)
	}
	return strings.Join(ids, "\x00")
}
