package remote

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

type pendingRule struct {
	decision    string
	sessionID   string
	toolPattern string
	scope       string
	patterns    []string
}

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
	st := &w.held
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

func (w *Workspace) grantAnswer(perm permission.PermissionRequest) map[string]any {
	st := &w.held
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
