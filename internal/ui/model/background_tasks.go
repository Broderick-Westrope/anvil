package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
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

// agentBusyWarning tells the user to wait for the busy agent, naming the
// background subagents when they alone keep it busy.
func (m *UI) agentBusyWarning() tea.Cmd {
	tasks := m.runningBackgroundTasks()
	if len(tasks) == 0 || m.foregroundTurnRunning() {
		return util.ReportWarn("Agent is busy, please wait...")
	}
	handles := make([]string, len(tasks))
	for i, task := range tasks {
		handles[i] = task.Handle
	}
	return util.ReportWarn("Background subagents are running: " + strings.Join(handles, ", "))
}

// backgroundRequester returns the handle of the background subagent whose
// work raised a prompt in sessionID: the nearest background child among the
// session and its parents, or "" when there is none.
func (m *UI) backgroundRequester(sessionID string) string {
	handles := make(map[string]string)
	for _, task := range m.com.Workspace.AgentRunningBackgroundTasks("") {
		handles[task.ChildSessionID] = task.Handle
	}
	if len(handles) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for id := sessionID; id != ""; {
		if handle, ok := handles[id]; ok {
			return handle
		}
		sess, err := m.com.Workspace.GetSession(ctx, id)
		if err != nil {
			return ""
		}
		id = sess.ParentSessionID
	}
	return ""
}

// backgroundTasksWorkspace is what the background task feature asks of the
// workspace.
type backgroundTasksWorkspace interface {
	CreateAgentToolSessionID(messageID, toolCallID string) string
	GetSubagentCall(ctx context.Context, callID string) (session.SubagentCall, error)
	AgentSubagentRunning(childSessionID string) bool
	AgentIsReady() bool
	AgentRunningBackgroundTasks(parentSessionID string) []agent.BackgroundTask
}

// backgroundTasksFeature shows background task calls in the root chat. A
// background call's tool result arrives as soon as its child starts, so
// its item follows the call's stored row instead: the feature loads the
// row once the result arrives, then each second while the call runs. Only
// top-level sessions run background calls, so only the root chat has
// them. It also asks before a quit from the command palette interrupts
// running background calls.
type backgroundTasksFeature struct {
	host featureHost
	ws   backgroundTasksWorkspace
	// started maps the tool call IDs of background calls whose result
	// hasn't arrived to the IDs of their messages.
	started map[string]string
	// running holds the tool call IDs of the root chat items whose call
	// runs.
	running map[string]struct{}
	ticking bool
}

func newBackgroundTasksFeature(host featureHost, ws backgroundTasksWorkspace) *backgroundTasksFeature {
	return &backgroundTasksFeature{
		host:    host,
		ws:      ws,
		started: make(map[string]string),
		running: make(map[string]struct{}),
	}
}

type (
	// backgroundTaskLoadedMsg carries a background call's stored row and
	// whether the call still runs, or the error loading the row.
	backgroundTaskLoadedMsg struct {
		messageID  string
		toolCallID string
		call       session.SubagentCall
		running    bool
		err        error
	}
	// backgroundTaskTickMsg reloads the rows of running background calls.
	backgroundTaskTickMsg struct{}
)

// Observe implements feature. It follows background calls and their
// results, live and in the messages a session or branch loads.
func (f *backgroundTasksFeature) Observe(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case pubsub.Event[message.Message]:
		if msg.Type == pubsub.DeletedEvent {
			return nil
		}
		return f.see([]message.Message{msg.Payload})
	case loadSessionMsg:
		return f.see(msg.messages)
	case navigateTreeDoneMsg:
		return f.see(msg.messages)
	}
	return nil
}

// see records the background calls msgs make, and loads the row of each
// whose result they carry.
func (f *backgroundTasksFeature) see(msgs []message.Message) tea.Cmd {
	var loads []tea.Cmd
	for _, msg := range msgs {
		for _, tc := range msg.ToolCalls() {
			var params agent.TaskParams
			if tc.Name == agent.TaskToolName && json.Unmarshal([]byte(tc.Input), &params) == nil && params.RunInBackground {
				f.started[tc.ID] = msg.ID
			}
		}
		for _, tr := range msg.ToolResults() {
			messageID, ok := f.started[tr.ToolCallID]
			if !ok {
				continue
			}
			delete(f.started, tr.ToolCallID)
			if !tr.IsError {
				loads = append(loads, f.load(messageID, tr.ToolCallID))
			}
		}
	}
	return tea.Batch(loads...)
}

// load loads the row of the background call toolCallID in messageID.
func (f *backgroundTasksFeature) load(messageID, toolCallID string) tea.Cmd {
	callID := f.ws.CreateAgentToolSessionID(messageID, toolCallID)
	return func() tea.Msg {
		loaded := backgroundTaskLoadedMsg{messageID: messageID, toolCallID: toolCallID}
		loaded.call, loaded.err = f.ws.GetSubagentCall(context.Background(), callID)
		if loaded.err != nil {
			if !errors.Is(loaded.err, sql.ErrNoRows) {
				slog.Warn("Failed to load task call", "call", callID, "error", loaded.err)
			}
			return loaded
		}
		// A later call can run the same child, so the row must say this
		// call still runs too.
		loaded.running = loaded.call.State == session.SubagentCallRunning && f.ws.AgentSubagentRunning(loaded.call.SessionID)
		return loaded
	}
}

// HandleMsg implements feature, claiming loaded rows and the feature's
// tick.
func (f *backgroundTasksFeature) HandleMsg(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case backgroundTaskLoadedMsg:
		return f.loaded(msg), true
	case backgroundTaskTickMsg:
		var cmds []tea.Cmd
		for id := range f.running {
			item, ok := f.host.RootChatItem(id).(*chat.AgentToolMessageItem)
			if !ok || !item.BackgroundRunning() {
				delete(f.running, id)
				continue
			}
			cmds = append(cmds, f.load(item.MessageID(), id))
		}
		f.ticking = len(f.running) > 0
		if f.ticking {
			cmds = append(cmds, tickBackgroundTasks())
		}
		return tea.Batch(cmds...), true
	}
	return nil, false
}

// loaded shows a loaded row on its item: running, or how the call ended. A
// row that failed to load ends the item in an unknown state, since nothing
// could tell when the call stops.
func (f *backgroundTasksFeature) loaded(msg backgroundTaskLoadedMsg) tea.Cmd {
	item, ok := f.host.RootChatItem(msg.toolCallID).(*chat.AgentToolMessageItem)
	if !ok || item.MessageID() != msg.messageID {
		return nil
	}
	if msg.err != nil {
		delete(f.running, msg.toolCallID)
		item.SetBackgroundChild(false, "", time.Now())
		return nil
	}
	item.SetChildSessionID(msg.call.SessionID)
	var finishedAt time.Time
	if msg.call.FinishedAt > 0 {
		finishedAt = time.Unix(msg.call.FinishedAt, 0)
	}
	item.SetBackgroundChild(msg.running, msg.call.State, finishedAt)
	if !msg.running {
		delete(f.running, msg.toolCallID)
		return nil
	}
	f.running[msg.toolCallID] = struct{}{}
	if f.ticking {
		return nil
	}
	f.ticking = true
	return tickBackgroundTasks()
}

// tickBackgroundTasks fires backgroundTaskTickMsg after one second.
func tickBackgroundTasks() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		return backgroundTaskTickMsg{}
	})
}

// HandleAction implements feature. A quit from anywhere but the quit
// dialog (the command palette) asks first while background task calls
// would be interrupted.
func (f *backgroundTasksFeature) HandleAction(action dialog.Action) (tea.Cmd, bool) {
	if _, ok := action.(dialog.ActionQuit); !ok {
		return nil, false
	}
	dialogs := f.host.Dialogs()
	if dialogs.ContainsDialog(dialog.QuitID) || !f.ws.AgentIsReady() || len(f.ws.AgentRunningBackgroundTasks("")) == 0 {
		return nil, false
	}
	dialogs.CloseDialog(dialog.CommandsID)
	return f.host.OpenQuitDialog(), true
}

// HandleKey implements feature.
func (*backgroundTasksFeature) HandleKey(tea.KeyPressMsg) (tea.Cmd, bool) { return nil, false }
