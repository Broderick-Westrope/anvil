package model

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

var ctrlCKey = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

func runningFixer(parent string) agent.BackgroundTask {
	return agent.BackgroundTask{
		CallID:          "call-1",
		ChildSessionID:  "child-1",
		ParentSessionID: parent,
		Handle:          "fixer-3a2f",
		Description:     "fix the bug",
		StartedAt:       time.Now().Add(-4 * time.Minute),
	}
}

func TestBackgroundTaskLabels(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	got := backgroundTaskLabels([]agent.BackgroundTask{
		{Handle: "fixer-3a2f", Description: "fix the bug", StartedAt: now.Add(-4 * time.Minute)},
		{Handle: "explore-1b2c", StartedAt: now.Add(-14 * time.Second)},
	}, now)

	require.Equal(t, []string{"fixer-3a2f: fix the bug (running 4m)", "explore-1b2c (running 14s)"}, got)
}

func TestQuitWithBackgroundTasksListsThemBeforeThePinPrompt(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.background = []agent.BackgroundTask{runningFixer("other-session")}
	f.ws.pinned = true

	f.press(ctrlCKey)
	require.IsType(t, &dialog.Quit{}, f.u.dialog.Dialog(dialog.QuitID))

	msgs := f.press(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.False(t, hasQuit(msgs))
	require.IsType(t, &dialog.QuitPinned{}, f.u.dialog.Dialog(dialog.QuitID))
}

func TestPaletteQuitWithBackgroundTasksAsksFirst(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.background = []agent.BackgroundTask{runningFixer("sess-1")}
	f.u.dialog.OpenDialog(&stubDialog{id: dialog.CommandsID, action: tea.QuitMsg{}})

	msgs := f.press(enterKey)
	require.False(t, hasQuit(msgs))
	require.False(t, f.u.dialog.ContainsDialog(dialog.CommandsID))
	require.IsType(t, &dialog.Quit{}, f.u.dialog.Dialog(dialog.QuitID))

	msgs = f.press(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.True(t, hasQuit(msgs))
}

func TestPaletteQuitWithoutBackgroundTasksQuits(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.u.dialog.OpenDialog(&stubDialog{id: dialog.CommandsID, action: tea.QuitMsg{}})

	require.True(t, hasQuit(f.press(enterKey)))
}

func TestReloadWithBackgroundTasksInterruptsThemBeforePausing(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.background = []agent.BackgroundTask{runningFixer("sess-1")}
	f.ws.busy = true

	msgs := f.pump(f.u.startReloadInstance())
	require.False(t, hasQuit(msgs))
	require.True(t, f.u.dialog.ContainsDialog(dialog.ReloadConfirmID))
	require.Empty(t, f.ws.eventLog(), "nothing is interrupted before the user confirms")

	msgs = f.press(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.True(t, hasQuit(msgs))
	require.Equal(t, []string{"interrupt", "pause"}, f.ws.eventLog())
	_, hasDeadline := f.ws.interruptCtx.Deadline()
	require.True(t, hasDeadline, "the interrupt wait is bounded")
}

func TestReloadWithBackgroundTasksRefusesWhileAParentTurnRuns(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.background = []agent.BackgroundTask{runningFixer("parent")}
	f.ws.busy = true
	f.ws.sessionBusy = map[string]bool{"parent": true}

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasInfo(msgs, "Agent is busy; wait for it or cancel it"), "messages: %v", msgs)
	require.Empty(t, f.ws.eventLog())
	f.requireIdle(t)
}

func TestReloadAbandonedAfterInterruptReopens(t *testing.T) {
	t.Parallel()
	tests := map[string]func(f *reloadFixture){
		"pause times out": func(f *reloadFixture) { f.ws.pauseErr = agent.ErrBusy },
		"handoff write fails": func(f *reloadFixture) {
			f.u.reloadOps.write = func(string, reload.Handoff) (string, error) {
				return "", errors.New("disk full")
			}
		},
		"draft changes while writing the handoff": func(f *reloadFixture) {
			f.u.reloadOps.write = func(dir string, h reload.Handoff) (string, error) {
				f.u.textarea.SetValue("late prompt")
				return reload.Write(dir, h)
			}
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReloadFixture(t)
			f.ws.background = []agent.BackgroundTask{runningFixer("sess-1")}
			setup(f)

			f.pump(f.u.startReloadInstance())
			msgs := f.press(tea.KeyPressMsg{Code: 'y', Text: "y"})

			require.False(t, hasQuit(msgs))
			events := f.ws.eventLog()
			require.Equal(t, "interrupt", events[0])
			require.Equal(t, "reopen", events[len(events)-1])
			f.requireIdle(t)
		})
	}
}

// backgroundTaskItem returns the root chat item of a background task call
// c1 in message m1, whose child is m1$$c1, with its tool result already
// arrived when result is set.
func backgroundTaskItem(t *testing.T, u *UI, result bool) chat.ToolMessageItem {
	t.Helper()
	input, err := json.Marshal(agent.TaskParams{SubagentType: "fixer", Description: "Fix the bug", Prompt: "go", RunInBackground: true})
	require.NoError(t, err)
	assistant := &message.Message{ID: "m1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "c1", Name: agent.TaskToolName, Input: string(input), Finished: true, StartedAt: time.Now().Add(-time.Minute).UnixMilli()},
	}}
	results := map[string]message.ToolResult{}
	if result {
		results["c1"] = message.ToolResult{ToolCallID: "c1", Content: "Started subagent fixer-3a2f in the background"}
	}
	items := chat.ExtractMessageItems(u.com.Styles, assistant, results, chat.ToolItemOptions{}, nil)
	item, ok := items[0].(chat.ToolMessageItem)
	require.True(t, ok)
	return item
}

func backgroundCall(state session.SubagentCallState, finishedAt int64) session.SubagentCall {
	return session.SubagentCall{
		ID: "m1$$c1", SessionID: "m1$$c1", Background: true, State: state,
		CreatedAt: time.Now().Add(-time.Minute).Unix(), FinishedAt: finishedAt,
	}
}

func TestReloadedBackgroundTaskRunsWhileItsChildRuns(t *testing.T) {
	t.Parallel()
	u, ws := newSubagentUI(t)
	ws.calls["m1$$c1"] = backgroundCall(session.SubagentCallRunning, 0)
	item := backgroundTaskItem(t, u, true)

	u.loadNestedToolCalls([]chat.MessageItem{item})

	bg, ok := item.(chat.BackgroundTaskItem)
	require.True(t, ok)
	require.True(t, bg.BackgroundRunning())
	require.Equal(t, "m1$$c1", bg.AgentDrillIn())
}

func TestReloadedBackgroundTaskShowsHowItsChildEnded(t *testing.T) {
	t.Parallel()
	u, ws := newSubagentUI(t)
	ws.stopped["m1$$c1"] = true
	ws.calls["m1$$c1"] = backgroundCall(session.SubagentCallInterrupted, time.Now().Unix())
	ws.messages["m1$$c1"] = []message.Message{{ID: "p", SessionID: "m1$$c1", Role: message.User}}
	ws.sessions["m1$$c1"] = session.Session{ID: "m1$$c1", ParentSessionID: "root", CreatedAt: time.Now().Add(-time.Minute).Unix(), UpdatedAt: time.Now().Add(time.Hour).Unix()}
	item := backgroundTaskItem(t, u, true)

	u.loadNestedToolCalls([]chat.MessageItem{item})

	require.False(t, item.(chat.BackgroundTaskItem).BackgroundRunning())
	rendered := ansi.Strip(item.Render(120))
	require.Contains(t, rendered, "interrupted")
	require.Contains(t, rendered, "· 1m", "the timer stops at the call's finish, not the session's last update")
}

func TestLiveBackgroundTaskFollowsItsChild(t *testing.T) {
	t.Parallel()
	u, ws := newSubagentUI(t)
	ws.calls["m1$$c1"] = backgroundCall(session.SubagentCallRunning, 0)
	item := backgroundTaskItem(t, u, false)
	u.chat.AppendMessages(item)
	bg := item.(chat.BackgroundTaskItem)

	cmd := u.appendSessionMessageToChat(u.chat, message.Message{ID: "t1", Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "c1", Content: "Started subagent fixer-3a2f in the background"},
	}})
	for _, msg := range cmdMsgs(cmd) {
		u.Update(msg)
	}
	require.True(t, bg.BackgroundRunning(), "the row says the child runs in the background")

	ws.stopped["m1$$c1"] = true
	ws.calls["m1$$c1"] = backgroundCall(session.SubagentCallFailed, time.Now().Unix())
	running, cmd := u.syncBackgroundTasks()
	require.False(t, running)
	for _, msg := range cmdMsgs(cmd) {
		u.Update(msg)
	}
	require.False(t, bg.BackgroundRunning())
	require.Contains(t, ansi.Strip(item.Render(120)), "failed")
}

func TestForegroundTaskIgnoresItsRow(t *testing.T) {
	t.Parallel()
	u, ws := newSubagentUI(t)
	ws.calls["m1$$c1"] = session.SubagentCall{ID: "m1$$c1", SessionID: "m1$$c1"}
	item := backgroundTaskItem(t, u, false)
	u.chat.AppendMessages(item)

	cmd := u.appendSessionMessageToChat(u.chat, message.Message{ID: "t1", Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "c1", Content: "done"},
	}})
	for _, msg := range cmdMsgs(cmd) {
		u.Update(msg)
	}

	require.False(t, item.(chat.BackgroundTaskItem).BackgroundRunning())
	require.False(t, item.(chat.Animatable).Spinning())
}
