package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
)

// backgroundTaskLabels describes each running background task call for a
// quit or reload confirmation.
func backgroundTaskLabels(tasks []agent.BackgroundTask, now time.Time) []string {
	labels := make([]string, len(tasks))
	for i, task := range tasks {
		name := task.Handle
		if task.Description != "" {
			name += ": " + task.Description
		}
		labels[i] = fmt.Sprintf("%s (running %s)", name, common.FormatDuration(now.Sub(task.StartedAt)))
	}
	return labels
}

// runningBackgroundTasks lists every session's running background task
// calls.
func (m *UI) runningBackgroundTasks() []agent.BackgroundTask {
	if !m.com.Workspace.AgentIsReady() {
		return nil
	}
	return m.com.Workspace.AgentRunningBackgroundTasks("")
}

// backgroundTaskLoadedMsg carries a task call's stored row and whether its
// child still runs, loaded when its tool result arrives or its background
// child stops.
type backgroundTaskLoadedMsg struct {
	toolCallID string
	call       session.SubagentCall
	running    bool
}

// loadBackgroundTaskCmd loads the row of item's task call, so a background
// call's item can follow its child.
func (m *UI) loadBackgroundTaskCmd(item chat.ToolMessageItem) tea.Cmd {
	ws := m.com.Workspace
	toolCallID := item.ToolCall().ID
	callID := ws.CreateAgentToolSessionID(item.MessageID(), toolCallID)
	return func() tea.Msg {
		call, err := ws.GetSubagentCall(context.Background(), callID)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				slog.Warn("Failed to load task call", "call", callID, "error", err)
			}
			return nil
		}
		return backgroundTaskLoadedMsg{toolCallID: toolCallID, call: call, running: ws.AgentSubagentRunning(call.SessionID)}
	}
}

// handleBackgroundTaskLoaded applies a loaded background call to its item,
// starting the elapsed tick while its child runs.
func (m *UI) handleBackgroundTaskLoaded(msg backgroundTaskLoadedMsg) tea.Cmd {
	if !msg.call.Background {
		return nil
	}
	item, ok := m.findMessageItem(msg.toolCallID).(chat.BackgroundTaskItem)
	if !ok || item.ID() != msg.toolCallID {
		return nil
	}
	applyBackgroundChild(item, msg.call, msg.running)
	if !msg.running || m.elapsedTickRunning {
		return nil
	}
	m.elapsedTickRunning = true
	return tickElapsedTime()
}

// applyBackgroundChild shows a background call's child on its item: running,
// or the state and finish time its row recorded.
func applyBackgroundChild(item chat.BackgroundTaskItem, call session.SubagentCall, running bool) {
	item.SetChildSessionID(call.SessionID)
	var finishedAt time.Time
	if call.FinishedAt > 0 {
		finishedAt = time.Unix(call.FinishedAt, 0)
	}
	item.SetBackgroundChild(running, call.State, finishedAt)
}

// syncBackgroundTasks clears the render caches of background task items
// whose child still runs, so their elapsed time moves, and loads the row of
// each whose child stopped. It reports whether any child still runs. Only
// top-level sessions run background calls, so only the root chat has them.
func (m *UI) syncBackgroundTasks() (running bool, cmd tea.Cmd) {
	var loads []tea.Cmd
	for i := range m.chat.Len() {
		item, ok := m.chat.ItemAt(i).(chat.BackgroundTaskItem)
		if !ok || !item.BackgroundRunning() {
			continue
		}
		if m.com.Workspace.AgentSubagentRunning(item.AgentDrillIn()) {
			chat.ClearItemCaches([]chat.MessageItem{item})
			running = true
			continue
		}
		loads = append(loads, m.loadBackgroundTaskCmd(item))
	}
	return running, tea.Batch(loads...)
}
