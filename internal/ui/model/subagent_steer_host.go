package model

import (
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func (h uiHost) ViewedSubagent() viewedSubagent {
	m := h.m
	entry, ok := m.viewedSessionEntry()
	if !ok {
		return viewedSubagent{}
	}
	v := viewedSubagent{label: entry.label, tool: runningTool(entry.chat), width: m.layout.main.Dx()}
	if entry.session != nil {
		v.startedAt = m.features.calls.CallStats(*entry.session).startedAt
	}
	return v
}

func (h uiHost) LaidOutFooterLines() int { return h.m.features.drillInFooterLines() }

func (h uiHost) ChiefLead(sessionID string) (workspace.ChiefLead, bool) {
	if h.m.features.leads == nil {
		return workspace.ChiefLead{}, false
	}
	return h.m.features.leads.lead(sessionID)
}

// runningTool is the name of the newest tool call in c still running, or
// "".
func runningTool(c *Chat) string {
	if c == nil {
		return ""
	}
	// A step's calls sit near the end; don't walk a long history.
	for i := c.Len() - 1; i >= max(0, c.Len()-30); i-- {
		t, ok := c.ItemAt(i).(chat.ToolMessageItem)
		if !ok || t.HasResult() || t.Status() != chat.ToolStatusRunning {
			continue
		}
		name := t.ToolCall().Name
		if name == "" {
			return ""
		}
		return strings.ToUpper(name[:1]) + name[1:]
	}
	return ""
}
