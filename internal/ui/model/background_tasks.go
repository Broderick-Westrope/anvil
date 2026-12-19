package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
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

// agentBusyWarning tells the user to wait for the busy agent. When
// background subagents alone keep it busy, it names them and says how to
// clear them.
func (m *UI) agentBusyWarning() tea.Cmd {
	tasks := m.runningBackgroundTasks()
	if len(tasks) == 0 || m.foregroundTurnRunning() {
		return util.ReportWarn("Agent is busy, please wait...")
	}
	handles := make([]string, len(tasks))
	for i, task := range tasks {
		handles[i] = task.Handle
	}
	return util.ReportWarn("Can't do that while background subagents run (" + strings.Join(handles, ", ") + "); wait for them or cancel them from their drill-in")
}

// backgroundTasksWorkspace is what the background task feature asks of the
// workspace.
type backgroundTasksWorkspace interface {
	CreateAgentToolSessionID(messageID, toolCallID string) string
	GetSubagentCall(ctx context.Context, callID string) (session.SubagentCall, error)
	AgentSubagentRunning(childSessionID string) bool
	AgentCallRunning(call session.SubagentCall) bool
	AgentIsReady() bool
	AgentRunningBackgroundTasks(parentSessionID string) []agent.BackgroundTask
	ChiefSessionID() string
}

// backgroundTasksFeature shows background task calls in the root chat. A
// background call's tool result arrives as soon as its child starts, so
// its item follows the call's stored row instead: the feature loads the
// row once the result arrives, and again when the call's SubagentCallChanged
// event says it ended. That event is only published in-process, so while any
// runs the rows are also re-read every backgroundTaskResyncInterval, which
// sees one another process ended, and a tick re-renders their elapsed times
// without a query. Only top-level sessions run background calls, so
// only the root chat has them. In a chief window every task call is a
// lead, which always runs in the background. It also asks before a quit
// from the command palette interrupts running background calls.
type backgroundTasksFeature struct {
	host featureHost
	ws   backgroundTasksWorkspace
	// started maps the tool call IDs of background calls whose result
	// hasn't arrived to the IDs of their messages.
	started map[string]string
	// running maps the tool call IDs of the root chat items whose call
	// runs to their call IDs.
	running map[string]string
	// loading holds the call IDs whose row is being loaded, true once an
	// event said the call changed after the load began.
	loading map[string]bool
	ticking bool
	// resyncing is set while a resync waits on its timer.
	resyncing bool
}

// backgroundTaskResyncInterval is how often running calls' rows are re-read.
const backgroundTaskResyncInterval = 30 * time.Second

func newBackgroundTasksFeature(host featureHost, ws backgroundTasksWorkspace) *backgroundTasksFeature {
	return &backgroundTasksFeature{
		host:    host,
		ws:      ws,
		started: make(map[string]string),
		running: make(map[string]string),
		loading: make(map[string]bool),
	}
}

type (
	// backgroundTaskLoadedMsg carries a background call's stored row and
	// whether the call still runs, or the error loading the row.
	backgroundTaskLoadedMsg struct {
		messageID  string
		toolCallID string
		callID     string
		call       session.SubagentCall
		running    bool
		err        error
	}
	// backgroundTaskTickMsg re-renders the items of running background
	// calls.
	backgroundTaskTickMsg struct{}
	// backgroundTaskResyncMsg re-reads the rows of running background
	// calls.
	backgroundTaskResyncMsg struct{}
)

// Observe implements feature. It follows background calls and their
// results, live and in the messages a session or branch loads, and the
// events that say a call ended.
func (f *backgroundTasksFeature) Observe(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case pubsub.Event[message.Message]:
		if msg.Type == pubsub.DeletedEvent {
			return nil
		}
		return f.see([]message.Message{msg.Payload})
	case pubsub.Event[agent.SubagentCallChanged]:
		return f.callChanged(msg.Payload)
	case loadSessionMsg:
		// Calls seen before, such as on a branch navigated away from, may
		// never see their result.
		clear(f.started)
		return f.see(msg.messages)
	case navigateTreeDoneMsg:
		return f.see(msg.messages)
	case util.ToolDrillInMsg:
		f.showSteerTarget(msg)
	}
	return nil
}

// showSteerTarget records, on a steer about to open its drill-in outside a
// chief window, whether the subagent it steered runs. A chief window's
// leads feature records a lead's state instead.
func (f *backgroundTasksFeature) showSteerTarget(drill util.ToolDrillInMsg) {
	item, ok := drill.ToolItem.(*chat.AgentToolMessageItem)
	if !ok || f.ws.ChiefSessionID() != "" {
		return
	}
	target := item.SteerTarget()
	switch {
	case target == "":
	case f.ws.AgentSubagentRunning(target):
		item.SetTargetState("working")
	default:
		item.SetTargetState("stopped")
	}
}

// callChanged reloads the row of a followed call that ended. A call's
// create event fires before its child counts as running, so it's left to
// the tool result.
func (f *backgroundTasksFeature) callChanged(ev agent.SubagentCallChanged) tea.Cmd {
	if ev.State == session.SubagentCallRunning {
		return nil
	}
	if _, ok := f.loading[ev.CallID]; ok {
		f.loading[ev.CallID] = true
		return nil
	}
	for toolCallID, callID := range f.running {
		if callID != ev.CallID {
			continue
		}
		if item, ok := f.host.RootChatItem(toolCallID).(*chat.AgentToolMessageItem); ok {
			return f.load(item.MessageID(), toolCallID)
		}
		delete(f.running, toolCallID)
	}
	return nil
}

// followed reports whether the task call with params runs in the
// background.
func (f *backgroundTasksFeature) followed(params agent.TaskParams) bool {
	return params.RunInBackground || f.ws.ChiefSessionID() != ""
}

// see records the background calls msgs make, and loads the row of each
// whose result they carry.
func (f *backgroundTasksFeature) see(msgs []message.Message) tea.Cmd {
	var loads []tea.Cmd
	for _, msg := range msgs {
		for _, tc := range msg.ToolCalls() {
			var params agent.TaskParams
			if tc.Name == agent.TaskToolName && json.Unmarshal([]byte(tc.Input), &params) == nil && f.followed(params) {
				f.started[tc.ID] = msg.ID
			}
		}
		for _, tr := range msg.ToolResults() {
			messageID, ok := f.started[tr.ToolCallID]
			if !ok {
				continue
			}
			delete(f.started, tr.ToolCallID)
			if tr.IsError {
				continue
			}
			// So the item doesn't show its tool result as success before
			// its row loads.
			if item, ok := f.host.RootChatItem(tr.ToolCallID).(*chat.AgentToolMessageItem); ok && item.MessageID() == messageID {
				item.SetBackgroundChild(true, session.SubagentCallRunning, time.Time{})
			}
			loads = append(loads, f.load(messageID, tr.ToolCallID))
		}
	}
	return tea.Batch(loads...)
}

// load loads the row of the background call toolCallID in messageID.
func (f *backgroundTasksFeature) load(messageID, toolCallID string) tea.Cmd {
	callID := f.ws.CreateAgentToolSessionID(messageID, toolCallID)
	f.loading[callID] = false
	return func() tea.Msg {
		loaded := backgroundTaskLoadedMsg{messageID: messageID, toolCallID: toolCallID, callID: callID}
		loaded.call, loaded.err = f.ws.GetSubagentCall(context.Background(), callID)
		if loaded.err != nil {
			if !errors.Is(loaded.err, sql.ErrNoRows) {
				slog.Warn("Failed to load task call", "call", callID, "error", loaded.err)
			}
			return loaded
		}
		// A later call can run the same child, so the row must say this
		// call still runs too. A lead's call may run in another process.
		loaded.running = loaded.call.State == session.SubagentCallRunning && f.ws.AgentSubagentRunning(loaded.call.SessionID)
		if f.ws.ChiefSessionID() != "" {
			loaded.running = f.ws.AgentCallRunning(loaded.call)
		}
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
		for _, id := range slices.Sorted(maps.Keys(f.running)) {
			item, ok := f.host.RootChatItem(id).(*chat.AgentToolMessageItem)
			if !ok || !item.BackgroundRunning() {
				delete(f.running, id)
				continue
			}
			chat.ClearItemCaches([]chat.MessageItem{item})
		}
		f.ticking = len(f.running) > 0
		if f.ticking {
			return tickBackgroundTasks(), true
		}
		return nil, true
	case backgroundTaskResyncMsg:
		f.resyncing = false
		var loads []tea.Cmd
		for _, id := range slices.Sorted(maps.Keys(f.running)) {
			item, ok := f.host.RootChatItem(id).(*chat.AgentToolMessageItem)
			if _, busy := f.loading[f.running[id]]; ok && !busy {
				loads = append(loads, f.load(item.MessageID(), id))
			}
		}
		return tea.Batch(append(loads, f.startResync())...), true
	}
	return nil, false
}

// loaded shows a loaded row on its item: running, or how the call ended. A
// call without a background row, such as a resume queued as a follow-up or
// one that fell back to the foreground, shows its tool result instead. A
// row that failed to load keeps its item as it was, followed, so the next
// resync reads it again.
func (f *backgroundTasksFeature) loaded(msg backgroundTaskLoadedMsg) tea.Cmd {
	changed := f.loading[msg.callID]
	delete(f.loading, msg.callID)
	item, ok := f.host.RootChatItem(msg.toolCallID).(*chat.AgentToolMessageItem)
	if !ok || item.MessageID() != msg.messageID {
		return nil
	}
	if errors.Is(msg.err, sql.ErrNoRows) {
		delete(f.running, msg.toolCallID)
		item.SetBackgroundChild(false, "", time.Now())
		return nil
	}
	if msg.err != nil {
		f.running[msg.toolCallID] = msg.callID
		return f.startResync()
	}
	item.SetChildSessionID(msg.call.SessionID)
	finishedAt := time.Now()
	if msg.call.FinishedAt > 0 {
		finishedAt = time.Unix(msg.call.FinishedAt, 0)
	}
	state := msg.call.State
	if !msg.call.Background {
		state = ""
	}
	item.SetBackgroundChild(msg.running, state, finishedAt)
	if !msg.running {
		delete(f.running, msg.toolCallID)
		return nil
	}
	f.running[msg.toolCallID] = msg.callID
	if changed {
		// The call ended while its row was read.
		return f.load(msg.messageID, msg.toolCallID)
	}
	var tick tea.Cmd
	if !f.ticking {
		f.ticking = true
		tick = tickBackgroundTasks()
	}
	return tea.Batch(tick, f.startResync())
}

// startResync arms the next resync while a followed call runs, unless one
// is armed.
func (f *backgroundTasksFeature) startResync() tea.Cmd {
	if f.resyncing || len(f.running) == 0 {
		return nil
	}
	f.resyncing = true
	return tea.Tick(backgroundTaskResyncInterval, func(time.Time) tea.Msg {
		return backgroundTaskResyncMsg{}
	})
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
