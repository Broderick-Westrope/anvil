package model

import (
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
)

// restartWaitsWorkspace is what restartWaits reads of the workspace.
type restartWaitsWorkspace interface {
	AgentDeferredToolCalls(sessionID string) []string
}

// restartWaitsMsg asks restartWaits to show sessionID's deferred calls,
// once its chat items exist.
type restartWaitsMsg struct{ sessionID string }

// restartWaits shows each tool call a restart deferred as waiting for the
// restart, not running, until its session's resume starts and runs it.
type restartWaits struct {
	host featureHost
	ws   restartWaitsWorkspace
	// shown holds the calls shown waiting, by session.
	shown map[string][]string
}

func newRestartWaits(host featureHost, ws restartWaitsWorkspace) *restartWaits {
	return &restartWaits{host: host, ws: ws, shown: map[string][]string{}}
}

// Observe syncs a session's calls after its busy state changes or its
// chat loads, which UI builds after Observe, hence the message.
func (r *restartWaits) Observe(msg tea.Msg) tea.Cmd {
	var sessionID string
	switch msg := msg.(type) {
	case pubsub.Event[agent.SessionBusyChanged]:
		sessionID = msg.Payload.SessionID
	case loadSessionMsg:
		if msg.session != nil {
			sessionID = msg.session.ID
		}
	case agentDrillInSessionLoadedMsg:
		sessionID = msg.sessionID
	}
	if sessionID == "" {
		return nil
	}
	return func() tea.Msg { return restartWaitsMsg{sessionID: sessionID} }
}

func (r *restartWaits) HandleMsg(msg tea.Msg) (tea.Cmd, bool) {
	m, ok := msg.(restartWaitsMsg)
	if !ok {
		return nil, false
	}
	r.sync(m.sessionID)
	return nil, true
}

// sync shows sessionID's deferred calls waiting, and those no longer
// deferred, which its resume now runs, running.
func (r *restartWaits) sync(sessionID string) {
	deferred := r.ws.AgentDeferredToolCalls(sessionID)
	for _, id := range r.shown[sessionID] {
		if slices.Contains(deferred, id) {
			continue
		}
		for _, item := range r.host.ToolItems(id) {
			if item.Status() == chat.ToolStatusWaitingForRestart {
				item.SetStatus(chat.ToolStatusRunning)
			}
		}
	}
	for _, id := range deferred {
		for _, item := range r.host.ToolItems(id) {
			item.SetStatus(chat.ToolStatusWaitingForRestart)
		}
	}
	if len(deferred) == 0 {
		delete(r.shown, sessionID)
		return
	}
	r.shown[sessionID] = deferred
}

func (*restartWaits) HandleKey(tea.KeyPressMsg) (tea.Cmd, bool) { return nil, false }

func (*restartWaits) HandleAction(dialog.Action) (tea.Cmd, bool) { return nil, false }
