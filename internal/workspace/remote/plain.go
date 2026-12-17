package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// -- Sessions --

// SaveSession saves only the title, as custom: its one caller saves an
// edited title.
func (w *Workspace) SaveSession(ctx context.Context, sess session.Session) (session.Session, error) {
	var saved api.Session
	if err := w.call(ctx, "session.rename", map[string]any{"id": sess.ID, "title": sess.Title, "custom": true}, &saved); err != nil {
		return session.Session{}, err
	}
	return apiconv.FromSession(saved), nil
}

func (w *Workspace) RenameSession(ctx context.Context, sessionID, title string, titleIsCustom bool) error {
	return w.call(ctx, "session.rename", map[string]any{"id": sessionID, "title": title, "custom": titleIsCustom}, nil)
}

func (w *Workspace) SetSessionPin(ctx context.Context, sessionID string, pinned bool, note string) error {
	return w.call(ctx, "session.pin", map[string]any{"id": sessionID, "pinned": pinned, "note": note}, nil)
}

func (w *Workspace) DeleteSession(ctx context.Context, sessionID string) error {
	return w.call(ctx, "session.delete", map[string]any{"id": sessionID}, nil)
}

// -- Messages --

func (w *Workspace) messages(ctx context.Context, method string, params map[string]any) ([]message.Message, error) {
	var wire []api.Message
	if _, err := w.c.Call(ctx, method, params, &wire); err != nil {
		return nil, err
	}
	return apiconv.FromMessages(wire)
}

func (w *Workspace) ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return w.messages(ctx, "message.list_user", map[string]any{"session_id": sessionID})
}

func (w *Workspace) ListUserMessagesByWorkingDir(ctx context.Context, workingDir string) ([]message.Message, error) {
	return w.messages(ctx, "message.list_user", map[string]any{"working_dir": workingDir})
}

func (w *Workspace) GetAllSessionMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return w.messages(ctx, "message.tree", map[string]any{"session_id": sessionID})
}

// GetBranchPath seeds the store like ListMessages, since the TUI opens a
// session from its branch path and later appends must find the messages.
func (w *Workspace) GetBranchPath(ctx context.Context, leafMessageID string) ([]message.Message, error) {
	w.mu.Lock()
	sessionID := w.transcript.Messages[leafMessageID].SessionID
	w.mu.Unlock()
	var wire api.Messages
	params := map[string]any{"session_id": sessionID, "leaf_id": leafMessageID}
	if _, err := w.c.Call(ctx, "message.branch_path", params, &wire); err != nil {
		return nil, err
	}
	msgs, err := apiconv.FromMessages(wire.Messages)
	if err != nil {
		return nil, err
	}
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

func (w *Workspace) MoveLeaf(ctx context.Context, sessionID, leafMessageID string) error {
	return w.call(ctx, "session.move_leaf", map[string]any{"session_id": sessionID, "leaf_id": leafMessageID}, nil)
}

func (w *Workspace) WriteMetadataEntry(ctx context.Context, sessionID string, params message.CreateMessageParams) error {
	if params.ParentMessageID != "" {
		return errors.New("metadata entries go on the session's current leaf; leave ParentMessageID empty")
	}
	entry, err := apiconv.MetadataEntry(sessionID, params)
	if err != nil {
		return err
	}
	return w.call(ctx, "message.write_metadata", entry, nil)
}

// -- Queue holds --

// AgentEditQueued takes the prompt back to edit; the server holds the
// queue until AgentEndQueueEdit releases the edit's hold.
func (w *Workspace) AgentEditQueued(sessionID, itemID string) (agent.QueuedInput, error) {
	var got struct {
		Input  api.QueuedInput `json:"input"`
		HoldID string          `json:"hold_id"`
	}
	if err := w.call(context.Background(), "queue.edit", map[string]any{"session_id": sessionID, "item_id": itemID}, &got); err != nil {
		return agent.QueuedInput{}, err
	}
	st := w.plain()
	w.release(st.putHold(st.editHolds, sessionID, got.HoldID))
	return apiconv.FromQueuedInput(got.Input), nil
}

func (w *Workspace) AgentEndQueueEdit(sessionID string) {
	st := w.plain()
	w.release(st.takeHold(st.editHolds, sessionID))
}

func (w *Workspace) AgentSetQueueDialogOpen(sessionID string, open bool) {
	st := w.plain()
	if !open {
		w.release(st.takeHold(st.dialogHolds, sessionID))
		return
	}
	var got struct {
		HoldID string `json:"hold_id"`
	}
	if err := w.call(context.Background(), "queue.hold", map[string]any{"session_id": sessionID}, &got); err != nil {
		slog.Warn("Failed to hold the attached queue", "session", sessionID, "error", err)
		return
	}
	w.release(st.putHold(st.dialogHolds, sessionID, got.HoldID))
}

func (w *Workspace) release(holdID string) {
	if holdID == "" {
		return
	}
	if err := w.call(context.Background(), "queue.release", map[string]any{"hold_id": holdID}, nil); err != nil {
		slog.Warn("Failed to release an attached queue hold", "hold", holdID, "error", err)
	}
}

// -- Subagents --

func (w *Workspace) AgentSteerSubagent(childSessionID, text string, interrupt bool) error {
	return w.call(context.Background(), "subagent.steer", map[string]any{"child_session_id": childSessionID, "text": text, "interrupt": interrupt}, nil)
}

func (w *Workspace) AgentCancelSubagent(childSessionID string) bool {
	var got struct {
		Cancelled bool `json:"cancelled"`
	}
	if err := w.call(context.Background(), "subagent.cancel", map[string]any{"child_session_id": childSessionID}, &got); err != nil {
		slog.Warn("Failed to cancel an attached subagent", "session", childSessionID, "error", err)
		return false
	}
	return got.Cancelled
}

// GetSubagentCall fails with sql.ErrNoRows, as in process, when the server
// answers not_found.
func (w *Workspace) GetSubagentCall(ctx context.Context, callID string) (session.SubagentCall, error) {
	var got api.StoredSubagentCall
	if _, err := w.c.Call(ctx, "subagent_call.get", map[string]any{"id": callID}, &got); err != nil {
		return session.SubagentCall{}, err
	}
	return apiconv.FromStoredSubagentCall(got), nil
}

func (w *Workspace) AgentRemoveSubagentSteer(childSessionID, id string) error {
	return w.call(context.Background(), "subagent.steer_remove", map[string]any{"child_session_id": childSessionID, "id": id}, nil)
}

func (w *Workspace) AgentTakeBackSubagentSteer(childSessionID, id string) (string, error) {
	var got struct {
		Text string `json:"text"`
	}
	if err := w.call(context.Background(), "subagent.steer_take_back", map[string]any{"child_session_id": childSessionID, "id": id}, &got); err != nil {
		return "", err
	}
	return got.Text, nil
}

func (w *Workspace) AgentRegenerateTitle(ctx context.Context, sessionID string) error {
	return w.call(ctx, "session.regenerate_title", map[string]any{"id": sessionID}, nil)
}

func (w *Workspace) AgentSummarize(ctx context.Context, sessionID string) error {
	return w.call(ctx, "session.compact", map[string]any{"id": sessionID}, nil)
}

func (w *Workspace) AgentCarryResults(ctx context.Context, sessionID string) (string, error) {
	var got struct {
		LeafID string `json:"leaf_id"`
	}
	if err := w.call(ctx, "session.carry_results", map[string]any{"id": sessionID}, &got); err != nil {
		return "", err
	}
	return got.LeafID, nil
}

// -- Branch summaries --

func (w *Workspace) AgentStartBranchSummary(req agent.BranchSummaryRequest) (string, error) {
	var got struct {
		RunID string `json:"run_id"`
	}
	params := map[string]any{
		"session_id": req.SessionID, "from_leaf_id": req.FromLeafID, "target_id": req.TargetID,
		"agent": req.Agent, "focus": req.Focus, "child_session_id": req.ChildSessionID,
	}
	if err := w.call(context.Background(), "branch_summary.start", params, &got); err != nil {
		return "", err
	}
	return got.RunID, nil
}

func (w *Workspace) AgentCancelBranchSummary(sessionID string) {
	if err := w.call(context.Background(), "branch_summary.cancel", map[string]any{"session_id": sessionID}, nil); err != nil {
		slog.Warn("Failed to cancel an attached branch summary", "session", sessionID, "error", err)
	}
}

func (w *Workspace) AgentDiscardBranchSummary(ctx context.Context, sessionID, summaryID string) error {
	return w.call(ctx, "branch_summary.discard", map[string]any{"session_id": sessionID, "summary_id": summaryID}, nil)
}

func (w *Workspace) AgentBranchSummarizers() []string {
	var agents []string
	if _, err := w.c.Call(context.Background(), "branch_summary.agents", nil, &agents); err != nil {
		slog.Warn("Failed to list the attached branch summarizers", "error", err)
		return nil
	}
	return agents
}

func (w *Workspace) AgentBranchWorthSummarizing(ctx context.Context, fromLeaf, target string) (bool, error) {
	w.mu.Lock()
	sessionID := w.transcript.Messages[fromLeaf].SessionID
	w.mu.Unlock()
	var got struct {
		Worth bool `json:"worth"`
	}
	params := map[string]any{"session_id": sessionID, "from_leaf_id": fromLeaf, "target_id": target}
	if _, err := w.c.Call(ctx, "branch_summary.worth", params, &got); err != nil {
		return false, err
	}
	return got.Worth, nil
}

// -- Model, permissions, file tracker, LSP, project --

// GetDefaultSmallModel returns the zero model when the call fails, as the
// signature leaves no room for an error.
func (w *Workspace) GetDefaultSmallModel(providerID string) config.SelectedModel {
	var got config.SelectedModel
	if _, err := w.c.Call(context.Background(), "model.default_small", map[string]any{"provider": providerID}, &got); err != nil {
		slog.Warn("Failed to read the attached default small model", "provider", providerID, "error", err)
	}
	return got
}

func (w *Workspace) PermissionUnresolvedCount(ctx context.Context, since time.Time) (int, error) {
	var got struct {
		Count int `json:"count"`
	}
	if _, err := w.c.Call(ctx, "permission.unresolved_count", map[string]any{"since": apiconv.UnixMillis(since)}, &got); err != nil {
		return 0, err
	}
	return got.Count, nil
}

func (w *Workspace) FileTrackerRecordRead(ctx context.Context, sessionID, path string) {
	if err := w.call(ctx, "filetracker.record_read", map[string]any{"session_id": sessionID, "path": path}, nil); err != nil {
		slog.Warn("Failed to record an attached file read", "path", path, "error", err)
	}
}

func (w *Workspace) FileTrackerLastReadTime(ctx context.Context, sessionID, path string) time.Time {
	var got struct {
		ReadAt int64 `json:"read_at"`
	}
	if _, err := w.c.Call(ctx, "filetracker.last_read", map[string]any{"session_id": sessionID, "path": path}, &got); err != nil {
		slog.Warn("Failed to read an attached file read time", "path", path, "error", err)
		return time.Time{}
	}
	return apiconv.FromUnixMillis(got.ReadAt)
}

func (w *Workspace) FileTrackerListReadFiles(ctx context.Context, sessionID string) ([]string, error) {
	var paths []string
	if _, err := w.c.Call(ctx, "filetracker.list", map[string]any{"session_id": sessionID}, &paths); err != nil {
		return nil, err
	}
	return paths, nil
}

func (w *Workspace) LSPStart(ctx context.Context, path string) {
	if err := w.call(ctx, "lsp.start", map[string]any{"path": path}, nil); err != nil {
		slog.Warn("Failed to start the attached LSP", "path", path, "error", err)
	}
}

// LSPStopAll does nothing: stopping the server's LSP clients would disturb
// its other clients, and idle reaping stops them anyway.
func (w *Workspace) LSPStopAll(context.Context) {}

func (w *Workspace) InitializePrompt() (string, error) {
	var got struct {
		Prompt string `json:"prompt"`
	}
	if _, err := w.c.Call(context.Background(), "project.init_prompt", nil, &got); err != nil {
		return "", err
	}
	return got.Prompt, nil
}

// -- MCP --

func (w *Workspace) mcpRefresh(ctx context.Context, name, what string) {
	if err := w.call(ctx, "mcp.refresh", map[string]any{"name": name, "what": what}, nil); err != nil {
		slog.Warn("Failed to refresh an attached MCP server", "name", name, "what", what, "error", err)
	}
}

func (w *Workspace) MCPRefreshPrompts(ctx context.Context, name string) {
	w.mcpRefresh(ctx, name, "prompts")
}

func (w *Workspace) MCPRefreshResources(ctx context.Context, name string) {
	w.mcpRefresh(ctx, name, "resources")
}

func (w *Workspace) RefreshMCPTools(ctx context.Context, name string) {
	w.mcpRefresh(ctx, name, "tools")
}

func (w *Workspace) MCPRoutes() ([]agenttools.MCPRouteInfo, bool) {
	var got api.MCPRoutes
	if _, err := w.c.Call(context.Background(), "mcp.routes", nil, &got); err != nil {
		slog.Warn("Failed to read the attached MCP routes", "error", err)
		return nil, false
	}
	return apiconv.FromMCPRoutes(got)
}

func (w *Workspace) ReadMCPResource(ctx context.Context, name, uri string) ([]workspace.MCPResourceContents, error) {
	var got []api.MCPResourceContents
	if _, err := w.c.Call(ctx, "mcp.resource_read", map[string]any{"name": name, "uri": uri}, &got); err != nil {
		return nil, err
	}
	out := make([]workspace.MCPResourceContents, 0, len(got))
	for _, c := range got {
		out = append(out, workspace.MCPResourceContents{URI: c.URI, MIMEType: c.MIMEType, Text: c.Text, Blob: c.Blob})
	}
	return out, nil
}

// GetMCPPrompt leaves the timeout to the server, which allows 30s.
func (w *Workspace) GetMCPPrompt(clientID, promptID string, args map[string]string) (string, error) {
	var got struct {
		Text string `json:"text"`
	}
	params := map[string]any{"client_id": clientID, "prompt_id": promptID, "args": args}
	if _, err := w.c.Call(context.Background(), "mcp.prompt_get", params, &got); err != nil {
		return "", err
	}
	return got.Text, nil
}

// mcpWrite makes an MCP toggle, which the server follows with a model
// rebuild, and fails with the rebuild's error when only that failed.
func (w *Workspace) mcpWrite(method string, params any) error {
	if err := w.configWrite(method, params); err != nil {
		return err
	}
	st := w.configState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.rebuildErr != nil {
		return fmt.Errorf("%s: rebuild the agent's models: %w", method, st.rebuildErr)
	}
	return nil
}

func (w *Workspace) EnableDockerMCP(context.Context) error {
	return w.mcpWrite("mcp.docker_set", map[string]any{"enabled": true})
}

func (w *Workspace) DisableDockerMCP() error {
	return w.mcpWrite("mcp.docker_set", map[string]any{"enabled": false})
}

func (w *Workspace) EnableMCP(_ context.Context, name string) error {
	return w.mcpWrite("mcp.set_enabled", map[string]any{"name": name, "enabled": true})
}

func (w *Workspace) DisableMCP(name string) error {
	return w.mcpWrite("mcp.set_enabled", map[string]any{"name": name, "enabled": false})
}

// MCPAuthenticate runs the flow on the server, which opens the browser on
// its own host, so openURL is never called. progress gets the stages the
// server reports on a second event stream, open for the length of the call.
func (w *Workspace) MCPAuthenticate(ctx context.Context, name string, _ func(string) error, progress func(mcpauth.Stage, string)) error {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	opened := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var seen uint64
	seenCh := make(chan struct{}, 1)
	go func() {
		_ = w.c.Events(streamCtx, []string{api.ScopeProject}, "", func(ev api.Event) error {
			once.Do(func() { close(opened) })
			if ev.Type == api.EventMCPAuthProgress {
				var p api.MCPAuthProgress
				if json.Unmarshal(ev.Data, &p) == nil && p.Name == name && progress != nil {
					if stage, ok := apiconv.FromMCPAuthStage(p.Stage); ok {
						progress(stage, p.Detail)
					}
				}
			}
			mu.Lock()
			seen = max(seen, seqOf(ev.Seq))
			mu.Unlock()
			select {
			case seenCh <- struct{}{}:
			default:
			}
			return nil
		})
		once.Do(func() { close(opened) })
	}()
	select {
	case <-opened:
	case <-time.After(readYourWritesTimeout):
	}
	seq, err := w.c.Call(ctx, "mcp.authenticate", map[string]any{"name": name}, nil)
	// Deliver the stages the call recorded before it returned.
	target := seqOf(seq)
	deadline := time.After(readYourWritesTimeout)
	for {
		mu.Lock()
		done := seen >= target
		mu.Unlock()
		if done {
			return err
		}
		select {
		case <-seenCh:
		case <-deadline:
			return err
		}
	}
}

// -- Permission rules --

// The permission dialog saves a rule by calling PermissionGrantSession or
// PermissionGrantForever once per input pattern, then PermissionGrant. On
// the wire that is one permission.answer, so the rule calls only record
// their pattern, and the grant sends them all (see grantAnswer). Whether a
// rule saved is known only then, so these never fail on save.

func (w *Workspace) PermissionGrantSession(sessionID, toolPattern, inputPattern string, action config.PermissionAction) error {
	return w.recordRule(pendingRule{decision: "allow_session", sessionID: sessionID, toolPattern: toolPattern}, inputPattern, action)
}

func (w *Workspace) PermissionGrantForever(toolPattern, inputPattern string, action config.PermissionAction, scope config.Scope) error {
	return w.recordRule(pendingRule{decision: "allow_forever", toolPattern: toolPattern, scope: wireScopes[scope]}, inputPattern, action)
}

func (w *Workspace) recordRule(rule pendingRule, inputPattern string, action config.PermissionAction) error {
	if action != config.PermissionAllow {
		return fmt.Errorf("only allow rules cross the anvil serve contract, not %q", action)
	}
	st := w.plain()
	st.mu.Lock()
	defer st.mu.Unlock()
	if prev := st.rule; prev != nil && prev.decision == rule.decision && prev.sessionID == rule.sessionID &&
		prev.toolPattern == rule.toolPattern && prev.scope == rule.scope {
		rule.patterns = prev.patterns
	}
	rule.patterns = append(rule.patterns, inputPattern)
	st.rule = &rule
	return nil
}

// grantAnswer returns permission.answer's params for granting perm: with
// the rule recorded for its tool and session, if any, else allow_once. It
// forgets the rule either way.
func (w *Workspace) grantAnswer(perm permission.PermissionRequest) map[string]any {
	st := w.plain()
	st.mu.Lock()
	rule := st.rule
	st.rule = nil
	st.mu.Unlock()
	params := map[string]any{"id": perm.ID, "decision": "allow_once"}
	if rule == nil || rule.toolPattern != perm.ToolName || rule.decision == "allow_session" && rule.sessionID != perm.SessionID {
		return params
	}
	params["decision"] = rule.decision
	params["tool_pattern"] = rule.toolPattern
	params["input_patterns"] = rule.patterns
	if rule.scope != "" {
		params["scope"] = rule.scope
	}
	return params
}

// grant sends perm's answer, logging a rule the server couldn't save; the
// prompt is allowed once regardless.
func (w *Workspace) grant(perm permission.PermissionRequest) {
	var got api.PermissionAnswerResult
	if err := w.call(context.Background(), "permission.answer", w.grantAnswer(perm), &got); err != nil {
		slog.Warn("Failed to answer an attached permission prompt", "id", perm.ID, "error", err)
		return
	}
	if got.RuleError != "" {
		slog.Warn("Permission rule not saved (allowed once)", "tool", perm.ToolName, "error", got.RuleError)
	}
}
