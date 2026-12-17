package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app/branchsummaries"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

var _ workspace.Workspace = (*Workspace)(nil)

// permissionParams decodes a prompt's tool parameters into the struct the
// permission dialog type-switches on. Tools not listed arrive as a map.
var permissionParams = map[string]func(json.RawMessage) any{
	agenttools.BashToolName:         decodeParams[agenttools.BashPermissionsParams],
	agenttools.DownloadToolName:     decodeParams[agenttools.DownloadPermissionsParams],
	agenttools.EditToolName:         decodeParams[agenttools.EditPermissionsParams],
	agenttools.WriteToolName:        decodeParams[agenttools.WritePermissionsParams],
	agenttools.MultiEditToolName:    decodeParams[agenttools.MultiEditPermissionsParams],
	agenttools.ViewToolName:         decodeParams[agenttools.ViewPermissionsParams],
	agenttools.LSToolName:           decodeParams[agenttools.LSPermissionsParams],
	agenttools.FetchToolName:        decodeParams[agenttools.FetchPermissionsParams],
	agenttools.AgenticFetchToolName: decodeParams[agenttools.AgenticFetchPermissionsParams],
}

func decodeParams[T any](raw json.RawMessage) any {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

func fromPermissionRequest(p api.PermissionRequest) permission.PermissionRequest {
	req := permission.PermissionRequest{
		ID: p.ID, SessionID: p.SessionID, ToolCallID: p.ToolCallID, ToolName: p.ToolName,
		Description: p.Description, Action: p.Action, Path: p.Path, Input: p.Input,
		InputSegments: p.InputSegments, BouncerNote: p.BouncerNote,
	}
	if len(p.Params) > 0 {
		if decode, ok := permissionParams[p.ToolName]; ok {
			req.Params = decode(p.Params)
		} else {
			var m map[string]any
			_ = json.Unmarshal(p.Params, &m)
			req.Params = m
		}
	}
	if len(p.Bouncer) > 0 {
		var b permission.AssessmentSummary
		if json.Unmarshal(p.Bouncer, &b) == nil {
			req.Bouncer = &b
		}
	}
	if len(p.Review) > 0 {
		var r permission.ReviewSummary
		if json.Unmarshal(p.Review, &r) == nil {
			req.Review = &r
		}
	}
	return req
}

var mcpEventTypes = map[string]mcp.EventType{
	"state_changed":     mcp.EventStateChanged,
	"tools_changed":     mcp.EventToolsListChanged,
	"prompts_changed":   mcp.EventPromptsListChanged,
	"resources_changed": mcp.EventResourcesListChanged,
	"needs_auth":        mcp.EventNeedsAuth,
}

var mcpStates = map[string]mcp.State{
	"disabled": mcp.StateDisabled, "starting": mcp.StateStarting, "connected": mcp.StateConnected,
	"error": mcp.StateError, "deferred": mcp.StateDeferred,
}

func errorOf(s string) error {
	if s == "" {
		return nil
	}
	return errors.New(s)
}

// applyOther converts the remaining event types into the TUI's messages.
func (w *Workspace) applyOther(ev api.Event) []tea.Msg {
	switch ev.Type {
	case api.EventSubagentCallChanged:
		var c api.SubagentCallChanged
		if json.Unmarshal(ev.Data, &c) != nil {
			return nil
		}
		return []tea.Msg{pubsub.Event[agent.SubagentCallChanged]{Type: pubsub.UpdatedEvent, MustDeliver: true, Payload: agent.SubagentCallChanged{
			CallID: c.CallID, SessionID: c.SessionID, ParentID: c.ParentID, State: session.SubagentCallState(c.State),
		}}}
	case api.EventLeadQuestionChanged:
		var q api.LeadQuestionChanged
		if json.Unmarshal(ev.Data, &q) != nil {
			return nil
		}
		return []tea.Msg{pubsub.Event[agent.LeadQuestionChanged]{Type: pubsub.UpdatedEvent, MustDeliver: true, Payload: agent.LeadQuestionChanged{
			QuestionID: q.QuestionID, LeadID: q.LeadID, ChiefID: q.ChiefID, State: session.QuestionState(q.State),
		}}}
	case api.EventSteersReturned:
		var s api.SteersReturned
		if json.Unmarshal(ev.Data, &s) != nil {
			return nil
		}
		return []tea.Msg{pubsub.Event[agent.SubagentSteersReturned]{Type: pubsub.CreatedEvent, Payload: agent.SubagentSteersReturned{
			RootSessionID: s.RootSessionID, SessionID: s.SessionID, Steers: s.Steers, Reason: s.Reason,
		}}}
	case api.EventNotification:
		var n api.Notification
		if json.Unmarshal(ev.Data, &n) != nil {
			return nil
		}
		return []tea.Msg{pubsub.Event[notify.Notification]{Type: pubsub.CreatedEvent, Payload: notify.Notification{
			SessionID: n.SessionID, SessionTitle: n.SessionTitle, Type: notify.Type(n.Type), ProviderID: n.ProviderID,
			Error: n.Error, Detail: n.Detail, Wait: time.Duration(n.WaitMillis) * time.Millisecond,
		}}}
	case api.EventMCPChanged:
		var m api.MCPChanged
		if json.Unmarshal(ev.Data, &m) != nil {
			return nil
		}
		return []tea.Msg{pubsub.Event[mcp.Event]{Type: pubsub.UpdatedEvent, Payload: mcp.Event{
			Type: mcpEventTypes[m.Kind], Name: m.Name, State: mcpStates[m.State], Error: errorOf(m.Error),
			Counts: mcp.Counts{Tools: m.Tools, Prompts: m.Prompts, Resources: m.Resources},
		}}}
	case api.EventSkillsChanged:
		var states []api.SkillState
		if json.Unmarshal(ev.Data, &states) != nil {
			return nil
		}
		out := make([]*skills.SkillState, 0, len(states))
		for _, s := range states {
			st := skills.StateNormal
			if s.State == "error" {
				st = skills.StateError
			}
			out = append(out, &skills.SkillState{Name: s.Name, Path: s.Path, State: st, Err: errorOf(s.Error)})
		}
		return []tea.Msg{pubsub.Event[skills.Event]{Type: pubsub.UpdatedEvent, Payload: skills.Event{States: out}}}
	case api.EventBranchSummaryChanged:
		var b api.BranchSummaryChanged
		if json.Unmarshal(ev.Data, &b) != nil {
			return nil
		}
		return []tea.Msg{pubsub.Event[branchsummaries.Event]{Type: pubsub.UpdatedEvent, MustDeliver: true, Payload: branchsummaries.Event{
			SessionID: b.SessionID, RunID: b.RunID, Agent: b.Agent, State: branchsummaries.State(b.State),
			SummaryID: b.SummaryID, Err: errorOf(b.Error),
		}}}
	}
	// lsp.changed: the TUI reads LSP state from the app package's globals,
	// which an attached process doesn't have; see LSPGetStates.
	return nil
}

// -- Sessions --

func (w *Workspace) CreateSession(ctx context.Context, title string) (session.Session, error) {
	var s api.Session
	if err := w.call(ctx, "session.create", map[string]any{"title": title}, &s); err != nil {
		return session.Session{}, err
	}
	return apiconv.FromSession(s), nil
}

func (w *Workspace) GetSession(ctx context.Context, sessionID string) (session.Session, error) {
	var s api.Session
	if _, err := w.c.Call(ctx, "session.get", map[string]any{"session_id": sessionID}, &s); err != nil {
		return session.Session{}, err
	}
	return apiconv.FromSession(s), nil
}

func (w *Workspace) ListSessions(ctx context.Context, workingDir string) ([]session.Session, error) {
	var list []api.Session
	params := map[string]any{"working_dir": workingDir, "all": workingDir == ""}
	if _, err := w.c.Call(ctx, "session.list", params, &list); err != nil {
		return nil, err
	}
	out := make([]session.Session, 0, len(list))
	for _, s := range list {
		out = append(out, apiconv.FromSession(s))
	}
	return out, nil
}

// ChiefSessionID is the attached instance's chief session, if it is the
// chief window.
func (w *Workspace) ChiefSessionID() string {
	if len(w.info.Instance.ChiefSessionIDs) == 0 {
		return ""
	}
	return w.info.Instance.ChiefSessionIDs[0]
}

func (w *Workspace) CreateAgentToolSessionID(messageID, toolCallID string) string {
	return messageID + "$$" + toolCallID
}

func (w *Workspace) ParseAgentToolSessionID(sessionID string) (string, string, bool) {
	for i := 0; i+1 < len(sessionID); i++ {
		if sessionID[i] == '$' && sessionID[i+1] == '$' {
			return sessionID[:i], sessionID[i+2:], true
		}
	}
	return "", "", false
}

// -- Messages --

func (w *Workspace) listMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	var wire api.Messages
	if _, err := w.c.Call(ctx, "message.list", map[string]any{"session_id": sessionID}, &wire); err != nil {
		return nil, err
	}
	msgs, err := apiconv.FromMessages(wire.Messages)
	if err != nil {
		return nil, err
	}
	// Seed the store, so appends to these messages apply; events newer
	// than the list's cursor will update them.
	w.mu.Lock()
	for _, m := range msgs {
		if _, ok := w.transcript.Messages[m.ID]; !ok {
			w.transcript.Messages[m.ID] = m
			w.transcript.Order = append(w.transcript.Order, m.ID)
		}
	}
	w.mu.Unlock()
	return msgs, nil
}

func (w *Workspace) ListMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return w.listMessages(ctx, sessionID)
}

// -- Agent --

// AgentRun keeps the in-process semantics the TUI relies on: it returns
// at once when the prompt queued, and otherwise when the turn finishes,
// with the turn's error.
func (w *Workspace) AgentRun(ctx context.Context, sessionID, prompt string, input agent.QueuedInput) error {
	var ticket api.TurnTicket
	params := map[string]any{"session_id": sessionID, "prompt": prompt, "input": apiconv.QueuedInput(input)}
	if _, err := w.c.Call(ctx, "turn.submit", params, &ticket); err != nil {
		return err
	}
	if ticket.Disposition == "queued" {
		return nil
	}
	done := make(chan error, 1)
	w.mu.Lock()
	w.turns[ticket.TurnID] = done
	w.mu.Unlock()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Workspace) AgentCancel(sessionID string) {
	_ = w.call(context.Background(), "turn.cancel", map[string]any{"session_id": sessionID}, nil)
}

func (w *Workspace) AgentIsSessionBusy(sessionID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.busy[sessionID]
}

func (w *Workspace) AgentIsBusy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range w.busy {
		if b {
			return true
		}
	}
	return false
}

func (w *Workspace) AgentIsForegroundBusy() bool { return w.AgentIsBusy() }

// AgentIsStepRunning reports whether assistantMessageID is the step in
// flight of a session, as the stream last said.
func (w *Workspace) AgentIsStepRunning(assistantMessageID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, id := range w.steps {
		if id == assistantMessageID {
			return true
		}
	}
	return false
}

// AgentModel reads the large model from this host's copy of the config;
// the contract doesn't carry the server's live model yet.
func (w *Workspace) AgentModel() workspace.AgentModel {
	cfg := w.store.Config()
	selected := cfg.Models[config.SelectedModelTypeLarge]
	m := workspace.AgentModel{ModelCfg: selected}
	if cm := cfg.GetModel(selected.Provider, selected.Model); cm != nil {
		m.CatwalkCfg = *cm
	}
	return m
}

// AgentIsReady is true once attached: the server only listens after its
// coordinator exists.
func (w *Workspace) AgentIsReady() bool { return true }

func (w *Workspace) queue(sessionID string) api.Queue {
	w.mu.Lock()
	q, ok := w.queues[sessionID]
	w.mu.Unlock()
	if ok {
		return q
	}
	var fetched api.Queue
	if _, err := w.c.Call(context.Background(), "queue.get", map[string]any{"session_id": sessionID}, &fetched); err != nil {
		return api.Queue{SessionID: sessionID}
	}
	w.mu.Lock()
	if _, ok := w.queues[sessionID]; !ok {
		w.queues[sessionID] = fetched
	}
	w.mu.Unlock()
	return fetched
}

func (w *Workspace) AgentQueuedPrompts(sessionID string) int { return len(w.queue(sessionID).Items) }

func (w *Workspace) AgentQueuedItems(sessionID string) []agent.QueuedItem {
	return apiconv.FromQueuedItems(w.queue(sessionID).Items)
}

func (w *Workspace) AgentQueuePaused(sessionID string) bool { return w.queue(sessionID).Paused }

func (w *Workspace) AgentRemoveQueued(sessionID, itemID string) (agent.QueuedInput, error) {
	var in api.QueuedInput
	if err := w.call(context.Background(), "queue.remove", map[string]any{"session_id": sessionID, "item_id": itemID}, &in); err != nil {
		return agent.QueuedInput{}, err
	}
	return apiconv.FromQueuedInput(in), nil
}

func (w *Workspace) AgentMoveQueued(sessionID, itemID string, delta int) error {
	return w.call(context.Background(), "queue.move", map[string]any{"session_id": sessionID, "item_id": itemID, "delta": delta}, nil)
}

func (w *Workspace) AgentSetQueuePaused(sessionID string, paused bool) {
	_ = w.call(context.Background(), "queue.pause", map[string]any{"session_id": sessionID, "paused": paused}, nil)
}

func (w *Workspace) AgentClearQueue(sessionID string) {
	_ = w.call(context.Background(), "queue.clear", map[string]any{"session_id": sessionID}, nil)
}

// SetComposerState reports this client's presence for a session.
func (w *Workspace) SetComposerState(sessionID string, open, hasDraft, navigating bool) {
	_, _ = w.c.Call(context.Background(), "client.presence", map[string]any{
		"session_id": sessionID, "open": open, "has_draft": hasDraft, "navigating": navigating,
	}, nil)
}

// -- Permissions --

func (w *Workspace) answer(perm permission.PermissionRequest, decision, reason string) {
	_ = w.call(context.Background(), "permission.answer", map[string]any{"id": perm.ID, "decision": decision, "reason": reason}, nil)
}

func (w *Workspace) PermissionGrant(perm permission.PermissionRequest) {
	w.answer(perm, "allow_once", "")
}

func (w *Workspace) PermissionDeny(perm permission.PermissionRequest, reason string) {
	w.answer(perm, "deny", reason)
}

func (w *Workspace) PermissionPending() (permission.PendingPermission, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending == nil {
		return permission.PendingPermission{}, false
	}
	p := w.pending
	return permission.PendingPermission{ID: p.ID, SessionID: p.SessionID, ToolCallID: p.ToolCallID, ToolName: p.ToolName}, true
}

func (w *Workspace) PermissionYoloLevel() config.YoloLevel {
	w.mu.Lock()
	defer w.mu.Unlock()
	return config.YoloLevel(w.modes.YoloLevel)
}

func (w *Workspace) PermissionSetYoloLevel(level config.YoloLevel) {
	_ = w.call(context.Background(), "modes.set", map[string]any{"yolo_level": int(level)}, nil)
}

func (w *Workspace) PermissionBouncerConfigured() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.modes.BouncerConfigured
}

func (w *Workspace) PermissionBouncerMode() permission.BouncerMode {
	w.mu.Lock()
	defer w.mu.Unlock()
	return permission.BouncerMode(w.modes.Bouncer)
}

func (w *Workspace) PermissionSetBouncerMode(mode permission.BouncerMode) {
	_ = w.call(context.Background(), "modes.set", map[string]any{"bouncer": string(mode)}, nil)
}

// -- Config, read from this host --

func (w *Workspace) DiagramsEnabled() bool { return w.store.DiagramsEnabled() }
func (w *Workspace) WorkingDir() string    { return w.info.Instance.WorkingDir }

func (w *Workspace) Shutdown() {}

// errNotCarried names the method in the error the TUI shows.
func errNotCarried(method string) error {
	return fmt.Errorf("%s: %w", method, ErrNotCarried)
}
