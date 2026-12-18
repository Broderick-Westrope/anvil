package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
)

// deferringWorkspace reports each session's deferred tool calls.
type deferringWorkspace struct {
	deferred map[string][]string
}

func (w *deferringWorkspace) AgentDeferredToolCalls(sessionID string) []string {
	return w.deferred[sessionID]
}

func busyChanged(sessionID string, busy bool) pubsub.Event[agent.SessionBusyChanged] {
	return pubsub.Event[agent.SessionBusyChanged]{Type: pubsub.UpdatedEvent, Payload: agent.SessionBusyChanged{SessionID: sessionID, Busy: busy}}
}

func taskItem(sty *styles.Styles, id string) chat.ToolMessageItem {
	return chat.NewToolMessageItem(sty, "a1", message.ToolCall{ID: id, Name: agent.TaskToolName, Input: `{"prompt":"fix it"}`, Finished: true}, nil, false, chat.ToolItemOptions{})
}

// offer gives msg to f as UI would: observed, and the message its command
// produces handled.
func offer(t *testing.T, f *restartWaits, msg tea.Msg) {
	t.Helper()
	cmd := f.Observe(msg)
	if cmd == nil {
		return
	}
	_, ok := f.HandleMsg(cmd())
	require.True(t, ok)
}

func TestADeferredCallWaitsForTheRestartUntilItsResumeStarts(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	item, other := taskItem(&sty, "tc1"), taskItem(&sty, "tc2")
	host := &fakeHost{chatItems: []chat.MessageItem{item, other}}
	ws := &deferringWorkspace{deferred: map[string][]string{"s": {"tc1"}}}
	f := newRestartWaits(host, ws)

	offer(t, f, busyChanged("s", false))
	require.Equal(t, chat.ToolStatusWaitingForRestart, item.Status())
	require.Equal(t, chat.ToolStatusRunning, other.Status())

	ws.deferred["s"] = nil
	offer(t, f, busyChanged("s", true))
	require.Equal(t, chat.ToolStatusRunning, item.Status(), "the resume runs it")
}

func TestOnlyTheCallsNoLongerDeferredGoBackToRunning(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	first, second := taskItem(&sty, "tc1"), taskItem(&sty, "tc2")
	host := &fakeHost{chatItems: []chat.MessageItem{first, second}}
	ws := &deferringWorkspace{deferred: map[string][]string{"s": {"tc1", "tc2"}}}
	f := newRestartWaits(host, ws)
	offer(t, f, busyChanged("s", false))

	ws.deferred["s"] = []string{"tc1"}
	offer(t, f, busyChanged("s", false))

	require.Equal(t, chat.ToolStatusWaitingForRestart, first.Status())
	require.Equal(t, chat.ToolStatusRunning, second.Status())
}

func TestALoadedSessionShowsItsDeferredCallsWaitingForTheRestart(t *testing.T) {
	t.Parallel()
	tests := map[string]tea.Msg{
		"root":     loadSessionMsg{session: &session.Session{ID: "s"}},
		"drill-in": agentDrillInSessionLoadedMsg{sessionID: "s"},
	}
	for name, msg := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sty := styles.TokyoNight()
			item := taskItem(&sty, "tc1")
			host := &fakeHost{chatItems: []chat.MessageItem{item}}
			f := newRestartWaits(host, &deferringWorkspace{deferred: map[string][]string{"s": {"tc1"}}})

			offer(t, f, msg)

			require.Equal(t, chat.ToolStatusWaitingForRestart, item.Status())
		})
	}
}

func TestAWithdrawnPromptsCallStaysWaitingWhenAnotherSessionsResumeStarts(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	item := taskItem(&sty, "tc1")
	item.SetStatus(chat.ToolStatusWaitingForRestart)
	host := &fakeHost{chatItems: []chat.MessageItem{item}}
	f := newRestartWaits(host, &deferringWorkspace{deferred: map[string][]string{"other": {"tc9"}}})

	offer(t, f, busyChanged("other", false))
	offer(t, f, busyChanged("other", true))

	require.Equal(t, chat.ToolStatusWaitingForRestart, item.Status())
}

func TestUIShowsADeferredCallWaitingForTheRestart(t *testing.T) {
	t.Parallel()
	u, _ := newTimerTestUI()
	u.features.register(newRestartWaits(uiHost{u}, &deferringWorkspace{deferred: map[string][]string{"s1": {"tc1"}}}))
	item := toolItemIn(u, "a1", runningBash("tc1", 0))
	u.chat.SetMessages(item)

	_, cmd := u.Update(busyChanged("s1", false))
	for _, msg := range collectMsgs(cmd) {
		if _, ok := msg.(restartWaitsMsg); ok {
			u.Update(msg)
		}
	}

	require.Equal(t, chat.ToolStatusWaitingForRestart, item.Status())
}
