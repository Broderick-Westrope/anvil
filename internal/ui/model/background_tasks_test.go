package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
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

func TestQuitOnAHostSaysBackgroundTasksKeepRunning(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.hosted = true
	f.ws.background = []agent.BackgroundTask{runningFixer("other-session")}

	f.press(ctrlCKey)

	view := drawDialog(f.u.dialog.Dialog(dialog.QuitID))
	require.Contains(t, view, "These subagents keep running on the host:")
	require.Contains(t, view, "fixer-3a2f")
	require.NotContains(t, view, "interrupted")
}

func TestQuitOnAHostWithBackgroundTasksOpensThePinPrompt(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.hosted = true
	f.ws.background = []agent.BackgroundTask{runningFixer("other-session")}
	f.ws.pinned = true

	f.press(ctrlCKey)

	require.IsType(t, &dialog.QuitPinned{}, f.u.dialog.Dialog(dialog.QuitID))
}

func TestQuitOnAPinnedSessionOpensThePinPrompt(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.pinned = true

	f.press(ctrlCKey)

	require.IsType(t, &dialog.QuitPinned{}, f.u.dialog.Dialog(dialog.QuitID))
}

func TestQuitWithoutASessionOrItsPinStateQuits(t *testing.T) {
	t.Parallel()
	tests := map[string]func(f *reloadFixture){
		"no session":           func(f *reloadFixture) { f.u.session = nil },
		"pin state unreadable": func(f *reloadFixture) { f.ws.getSessionErr = errors.New("database is locked") },
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReloadFixture(t)
			f.ws.pinned = true
			setup(f)

			require.True(t, hasQuit(cmdMsgs(f.u.quit())))
		})
	}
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

func TestPaletteQuitOnAHostWithBackgroundTasksQuits(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.hosted = true
	f.ws.background = []agent.BackgroundTask{runningFixer("sess-1")}
	f.u.dialog.OpenDialog(&stubDialog{id: dialog.CommandsID, action: tea.QuitMsg{}})

	msgs := f.press(enterKey)
	require.True(t, hasQuit(msgs))
	require.False(t, f.u.dialog.ContainsDialog(dialog.QuitID))
}

func TestPaletteQuitWithoutBackgroundTasksQuits(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.u.dialog.OpenDialog(&stubDialog{id: dialog.CommandsID, action: tea.QuitMsg{}})

	require.True(t, hasQuit(f.press(enterKey)))
}

func TestAReloadDrainsBackgroundTasksWithoutAskingOrInterruptingThem(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.background = []agent.BackgroundTask{runningFixer("parent")}
	f.ws.busy = true
	f.ws.sessionBusy = map[string]struct{}{"parent": {}}

	msgs := f.pump(f.u.startReloadInstance())

	require.True(t, hasQuit(msgs), "messages: %v", msgs)
	require.Equal(t, []string{"drain"}, f.ws.eventLog(), "the drain stops them for the next process to resume")
}

func TestAReloadAbandonedAfterTheDrainResumesInPlace(t *testing.T) {
	t.Parallel()
	tests := map[string]func(f *reloadFixture){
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

			msgs := f.pump(f.u.startReloadInstance())

			require.False(t, hasQuit(msgs))
			require.Equal(t, []string{"drain", "resume"}, f.ws.eventLog())
			f.requireIdle(t)
		})
	}
}

// backgroundTasksFake is the workspace the background task feature asks.
type backgroundTasksFake struct {
	calls   map[string]session.SubagentCall
	stopped map[string]struct{}
	tasks   []agent.BackgroundTask
	// gets counts the rows loaded.
	gets int
	// chief is the chief session this window holds, or "".
	chief string
	// live are the other processes still alive, by instance ID.
	live map[string]bool
	// getErr fails the next row load.
	getErr error
}

func (w *backgroundTasksFake) AgentCallRunning(call session.SubagentCall) bool {
	return call.State == session.SubagentCallRunning && (w.AgentSubagentRunning(call.SessionID) || w.live[call.InstanceID])
}

func (w *backgroundTasksFake) ChiefSessionID() string { return w.chief }

func (*backgroundTasksFake) CreateAgentToolSessionID(messageID, toolCallID string) string {
	return messageID + "$$" + toolCallID
}

func (w *backgroundTasksFake) GetSubagentCall(_ context.Context, id string) (session.SubagentCall, error) {
	w.gets++
	if err := w.getErr; err != nil {
		w.getErr = nil
		return session.SubagentCall{}, err
	}
	c, ok := w.calls[id]
	if !ok {
		return session.SubagentCall{}, sql.ErrNoRows
	}
	return c, nil
}

func (w *backgroundTasksFake) AgentSubagentRunning(id string) bool {
	_, stopped := w.stopped[id]
	return !stopped
}

func (*backgroundTasksFake) AgentIsReady() bool { return true }

func (*backgroundTasksFake) BackgroundTasksOutliveWindow() bool { return false }

func (w *backgroundTasksFake) AgentRunningBackgroundTasks(string) []agent.BackgroundTask {
	return w.tasks
}

type backgroundTasksFixture struct {
	f    *backgroundTasksFeature
	host *fakeHost
	ws   *backgroundTasksFake
	sty  *styles.Styles
}

func newBackgroundTasksFixture(t *testing.T) *backgroundTasksFixture {
	t.Helper()
	sty := styles.TokyoNight()
	ws := &backgroundTasksFake{calls: map[string]session.SubagentCall{}, stopped: map[string]struct{}{}}
	host := &fakeHost{session: &session.Session{ID: "root"}, overlay: dialog.NewOverlay()}
	return &backgroundTasksFixture{f: newBackgroundTasksFeature(host, ws), host: host, ws: ws, sty: &sty}
}

// taskCall returns assistant message m1 making the task call id, in the
// background when background is set.
func taskCall(t *testing.T, id string, background bool) message.Message {
	t.Helper()
	input, err := json.Marshal(agent.TaskParams{SubagentType: "fixer", Description: "Fix the bug", Prompt: "go", RunInBackground: background})
	require.NoError(t, err)
	return message.Message{ID: "m1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: id, Name: agent.TaskToolName, Input: string(input), Finished: true, StartedAt: time.Now().Add(-time.Minute).UnixMilli()},
	}}
}

func taskResult(id string, isError bool) message.Message {
	return message.Message{ID: "t-" + id, Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: id, Name: agent.TaskToolName, Content: "Started subagent fixer-3a2f in the background", IsError: isError},
	}}
}

// show puts the chat item of call id, made by assistant, in the root chat.
func (x *backgroundTasksFixture) show(t *testing.T, assistant message.Message, id string) *chat.AgentToolMessageItem {
	t.Helper()
	for _, item := range chat.ExtractMessageItems(x.sty, &assistant, nil, chat.ToolItemOptions{}, nil) {
		if item.ID() == id {
			agentItem, ok := item.(*chat.AgentToolMessageItem)
			require.True(t, ok)
			agentItem.SetResult(&message.ToolResult{ToolCallID: id})
			x.host.chatItems = append(x.host.chatItems, agentItem)
			return agentItem
		}
	}
	t.Fatalf("no item %s", id)
	return nil
}

// handle offers every message cmd produces to the feature, returning the
// commands it handed back.
func (x *backgroundTasksFixture) handle(t *testing.T, cmd tea.Cmd) []tea.Cmd {
	t.Helper()
	var out []tea.Cmd
	for _, msg := range cmdMsgs(cmd) {
		next, ok := x.f.HandleMsg(msg)
		require.True(t, ok, "the feature claims %T", msg)
		out = append(out, next)
	}
	return out
}

func backgroundCall(id string, state session.SubagentCallState, finishedAt int64) session.SubagentCall {
	return session.SubagentCall{
		ID: id, SessionID: id, Background: true, State: state,
		CreatedAt: time.Now().Add(-time.Minute).Unix(), FinishedAt: finishedAt,
	}
}

func callChanged(callID string, state session.SubagentCallState) pubsub.Event[agent.SubagentCallChanged] {
	return pubsub.Event[agent.SubagentCallChanged]{Type: pubsub.UpdatedEvent, Payload: agent.SubagentCallChanged{
		CallID: callID, SessionID: callID, ParentID: "root", State: state,
	}}
}

func TestBackgroundTaskFollowsItsChildUntilItsCallEnds(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	assistant := taskCall(t, "c1", true)
	require.Nil(t, x.f.Observe(created("root", assistant)))
	item := x.show(t, assistant, "c1")

	ticks := x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))
	require.True(t, item.BackgroundRunning())
	require.Equal(t, "m1$$c1", item.AgentDrillIn())
	require.Len(t, ticks, 1)
	require.NotNil(t, ticks[0], "the tick starts while the child runs")

	gets := x.ws.gets
	next, ok := x.f.HandleMsg(backgroundTaskTickMsg{})
	require.True(t, ok)
	require.NotNil(t, next, "the tick keeps going while the child runs")
	require.Equal(t, gets, x.ws.gets, "the tick re-renders without a query")
	require.Nil(t, x.f.Observe(callChanged("other", session.SubagentCallCompleted)), "another call's end loads nothing")

	x.ws.stopped["m1$$c1"] = struct{}{}
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallFailed, time.Now().Unix())
	x.handle(t, x.f.Observe(callChanged("m1$$c1", session.SubagentCallFailed)))

	require.False(t, item.BackgroundRunning())
	require.Contains(t, ansi.Strip(item.Render(120)), "failed")
	next, _ = x.f.HandleMsg(backgroundTaskTickMsg{})
	require.Nil(t, next, "the tick stops once no child runs")
}

func TestBackgroundTaskIgnoresItsCallsCreateEvent(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	assistant := taskCall(t, "c1", true)
	x.f.Observe(created("root", assistant))
	x.show(t, assistant, "c1")
	x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))

	require.Nil(t, x.f.Observe(callChanged("m1$$c1", session.SubagentCallRunning)))
}

func TestBackgroundTaskEndingWhileItsRowLoadsReloads(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	assistant := taskCall(t, "c1", true)
	x.f.Observe(created("root", assistant))
	item := x.show(t, assistant, "c1")
	load := x.f.Observe(created("root", taskResult("c1", false)))
	loaded := cmdMsgs(load)

	x.ws.stopped["m1$$c1"] = struct{}{}
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallCompleted, time.Now().Unix())
	require.Nil(t, x.f.Observe(callChanged("m1$$c1", session.SubagentCallCompleted)), "the load in flight is marked instead")
	require.Len(t, loaded, 1)
	reload, ok := x.f.HandleMsg(loaded[0])
	require.True(t, ok)
	x.handle(t, reload)

	require.False(t, item.BackgroundRunning(), "the stale running row was reloaded")
}

func TestChiefWindowFollowsEveryTaskCallInTheBackground(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.chief = "root"
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	assistant := taskCall(t, "c1", false)
	x.f.Observe(created("root", assistant))
	item := x.show(t, assistant, "c1")

	x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))

	require.True(t, item.BackgroundRunning(), "a lead runs in the background without run_in_background")
}

func TestBackgroundTaskResultMarksItsRootItemBeforeItsRowLoads(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	assistant := taskCall(t, "c1", true)
	require.Nil(t, x.f.Observe(created("root", assistant)))
	item := x.show(t, assistant, "c1")
	require.False(t, item.BackgroundRunning())

	require.NotNil(t, x.f.Observe(created("root", taskResult("c1", false))))

	require.True(t, item.BackgroundRunning())
	require.True(t, item.Spinning())
}

func TestReloadedBackgroundTaskShowsHowItsChildEnded(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.stopped["m1$$c1"] = struct{}{}
	// Whole seconds, as the row stores them, so the duration is exact.
	started := time.Now().Truncate(time.Second).Add(-10 * time.Minute)
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallInterrupted, started.Add(time.Minute).Unix())
	assistant := taskCall(t, "c1", true)
	item := x.show(t, assistant, "c1")
	item.SetStartedAt(started)

	x.handle(t, x.f.Observe(loadSessionMsg{messages: []message.Message{assistant, taskResult("c1", false)}}))

	require.False(t, item.BackgroundRunning())
	rendered := ansi.Strip(item.Render(120))
	require.Contains(t, rendered, "interrupted")
	require.Contains(t, rendered, "· 1m", "the timer stops at the call's finish")
}

func TestEndedBackgroundTaskWithoutAFinishTimeStopsItsTimerNow(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.stopped["m1$$c1"] = struct{}{}
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallFailed, 0)
	assistant := taskCall(t, "c1", true)
	item := x.show(t, assistant, "c1")
	item.SetStartedAt(time.Now().Add(-2 * time.Minute))

	x.handle(t, x.f.Observe(loadSessionMsg{messages: []message.Message{assistant, taskResult("c1", false)}}))

	require.False(t, item.BackgroundRunning())
	require.Contains(t, ansi.Strip(item.Render(120)), "· 2m · failed")
}

func TestBackgroundTaskResultAfterASkippedOneStillLoads(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	assistant := taskCall(t, "c1", true)
	assistant.Parts = append(assistant.Parts, taskCall(t, "c2", true).Parts...)
	require.Nil(t, x.f.Observe(created("root", assistant)))
	item := x.show(t, assistant, "c2")
	results := message.Message{ID: "t", Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "unknown", Name: agent.TaskToolName, Content: "done"},
		message.ToolResult{ToolCallID: "c1", Name: agent.TaskToolName, Content: "refused", IsError: true},
		message.ToolResult{ToolCallID: "c2", Name: agent.TaskToolName, Content: "Started subagent fixer-3a2f in the background"},
	}}

	require.NotNil(t, x.f.Observe(created("root", results)))

	require.True(t, item.BackgroundRunning())
}

func TestBackgroundTaskIgnoresAnItemFromAnotherMessage(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	require.Nil(t, x.f.Observe(created("root", taskCall(t, "c1", true))))
	other := taskCall(t, "c1", true)
	other.ID = "m2"
	item := x.show(t, other, "c1")

	loads := x.f.Observe(created("root", taskResult("c1", false)))
	require.False(t, item.BackgroundRunning(), "the result belongs to another message's call")

	x.handle(t, loads)
	require.False(t, item.BackgroundRunning(), "the row belongs to another message's call")
	require.Empty(t, x.f.running)
}

func TestBackgroundTaskTickDropsStaleItems(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	x.ws.calls["m1$$c2"] = backgroundCall("m1$$c2", session.SubagentCallRunning, 0)
	assistant := taskCall(t, "c1", true)
	assistant.Parts = append(assistant.Parts, taskCall(t, "c2", true).Parts...)
	x.show(t, assistant, "c1")
	second := x.show(t, assistant, "c2")
	x.handle(t, x.f.Observe(loadSessionMsg{messages: []message.Message{assistant, taskResult("c1", false), taskResult("c2", false)}}))
	require.True(t, second.BackgroundRunning())

	// c1's item leaves the root chat.
	x.host.chatItems = x.host.chatItems[1:]
	next, ok := x.f.HandleMsg(backgroundTaskTickMsg{})
	require.True(t, ok)
	require.NotNil(t, next)
	require.Equal(t, map[string]string{"c2": "m1$$c2"}, x.f.running)
	require.Nil(t, x.f.Observe(callChanged("m1$$c1", session.SubagentCallCompleted)), "a dropped item loads nothing")
}

func TestBackgroundTaskTickDropsEveryStaleItem(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	x.ws.calls["m1$$c2"] = backgroundCall("m1$$c2", session.SubagentCallRunning, 0)
	assistant := taskCall(t, "c1", true)
	assistant.Parts = append(assistant.Parts, taskCall(t, "c2", true).Parts...)
	x.show(t, assistant, "c1")
	x.show(t, assistant, "c2")
	x.handle(t, x.f.Observe(loadSessionMsg{messages: []message.Message{assistant, taskResult("c1", false), taskResult("c2", false)}}))

	x.host.chatItems = nil
	next, ok := x.f.HandleMsg(backgroundTaskTickMsg{})

	require.True(t, ok)
	require.Nil(t, next, "the tick stops")
	require.Empty(t, x.f.running)
}

func TestBackgroundTaskEndReloadsItsOwnRowAmongMany(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	assistant := message.Message{ID: "m1", Role: message.Assistant}
	msgs := []message.Message{assistant}
	ids := []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8"}
	for _, id := range ids {
		x.ws.calls["m1$$"+id] = backgroundCall("m1$$"+id, session.SubagentCallRunning, 0)
		assistant.Parts = append(assistant.Parts, taskCall(t, id, true).Parts...)
		msgs = append(msgs, taskResult(id, false))
	}
	msgs[0] = assistant
	items := map[string]*chat.AgentToolMessageItem{}
	for _, id := range ids {
		items[id] = x.show(t, assistant, id)
	}
	x.handle(t, x.f.Observe(loadSessionMsg{messages: msgs}))

	for _, id := range ids {
		x.ws.calls["m1$$"+id] = backgroundCall("m1$$"+id, session.SubagentCallCompleted, time.Now().Unix())
		x.handle(t, x.f.Observe(callChanged("m1$$"+id, session.SubagentCallCompleted)))
		require.False(t, items[id].BackgroundRunning(), "%s's end reloads its row", id)
	}
}

func TestRunningBackgroundTaskResyncsItsRowEvery30Seconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := newBackgroundTasksFixture(t)
		x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
		assistant := taskCall(t, "c1", true)
		x.f.Observe(created("root", assistant))
		x.show(t, assistant, "c1")
		started := time.Now()

		timers := cmdMsgs(tea.Batch(x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))...))

		require.Contains(t, timers, tea.Msg(backgroundTaskResyncMsg{}))
		require.Equal(t, 30*time.Second, time.Since(started))
	})
}

func TestBackgroundTaskResyncSeesACallEndedInAnotherProcess(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	assistant := taskCall(t, "c1", true)
	x.f.Observe(created("root", assistant))
	item := x.show(t, assistant, "c1")
	x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))
	require.True(t, item.BackgroundRunning())

	// Another process adopts the call as interrupted, with no event here.
	x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallInterrupted, time.Now().Unix())
	resync, ok := x.f.HandleMsg(backgroundTaskResyncMsg{})
	require.True(t, ok)
	x.handle(t, resync)

	require.False(t, item.BackgroundRunning())
	require.Contains(t, ansi.Strip(item.Render(120)), "interrupted")
	gets := x.ws.gets
	resync, _ = x.f.HandleMsg(backgroundTaskResyncMsg{})
	require.Nil(t, resync, "no queries once none runs")
	require.Equal(t, gets, x.ws.gets)
}

func TestBackgroundTaskResyncRearmsWhileARowStillLoads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := newBackgroundTasksFixture(t)
		x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
		assistant := taskCall(t, "c1", true)
		x.f.Observe(created("root", assistant))
		x.show(t, assistant, "c1")
		x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))
		require.NotNil(t, x.f.Observe(callChanged("m1$$c1", session.SubagentCallCompleted)), "a load left in flight")

		resync, ok := x.f.HandleMsg(backgroundTaskResyncMsg{})

		require.True(t, ok)
		gets := x.ws.gets
		require.Equal(t, []tea.Msg{backgroundTaskResyncMsg{}}, cmdMsgs(resync), "the call still runs, so the next resync is armed")
		require.Equal(t, gets, x.ws.gets, "the load in flight isn't doubled")
	})
}

func TestChiefWindowShowsACallAnotherLiveProcessRunsAsRunning(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		live bool
		want bool
	}{
		"its owner lives": {live: true, want: true},
		"its owner died":  {live: false, want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newBackgroundTasksFixture(t)
			x.ws.chief = "root"
			x.ws.live = map[string]bool{"other": tc.live}
			call := backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
			call.InstanceID = "other"
			x.ws.calls[call.ID] = call
			x.ws.stopped[call.SessionID] = struct{}{}
			assistant := taskCall(t, "c1", false)
			x.f.Observe(created("root", assistant))
			item := x.show(t, assistant, "c1")

			x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))

			require.Equal(t, tc.want, item.BackgroundRunning())
		})
	}
}

func TestOlderBackgroundTaskOnARunningChildShowsItsOwnEnd(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	first := backgroundCall("m1$$c1", session.SubagentCallCompleted, time.Now().Unix())
	second := backgroundCall("m1$$c2", session.SubagentCallRunning, 0)
	second.SessionID = first.SessionID
	x.ws.calls[first.ID], x.ws.calls[second.ID] = first, second
	assistant := taskCall(t, "c1", true)
	assistant.Parts = append(assistant.Parts, taskCall(t, "c2", true).Parts...)
	firstItem := x.show(t, assistant, "c1")
	secondItem := x.show(t, assistant, "c2")

	x.handle(t, x.f.Observe(loadSessionMsg{messages: []message.Message{assistant, taskResult("c1", false), taskResult("c2", false)}}))

	require.False(t, firstItem.BackgroundRunning(), "its own row completed, though a later call runs its child")
	require.True(t, secondItem.BackgroundRunning())
}

func TestBackgroundTaskWithoutABackgroundRowShowsItsToolResult(t *testing.T) {
	t.Parallel()
	tests := map[string]*session.SubagentCall{
		"no row":            nil,
		"foreground row":    {ID: "m1$$c1", SessionID: "m1$$c1"},
		"row with no state": {ID: "m1$$c1", SessionID: "m1$$c1", Background: true},
	}
	for name, call := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newBackgroundTasksFixture(t)
			if call != nil {
				x.ws.calls[call.ID] = *call
			}
			assistant := taskCall(t, "c1", true)
			x.f.Observe(created("root", assistant))
			item := x.show(t, assistant, "c1")

			x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))

			require.False(t, item.BackgroundRunning())
			require.False(t, item.Spinning())
			require.Contains(t, ansi.Strip(item.Render(120)), ansi.Strip(x.sty.Tool.IconSuccess.String())+" Fixer")
			next, _ := x.f.HandleMsg(backgroundTaskTickMsg{})
			require.Nil(t, next, "nothing is left to tick for")
		})
	}
}

func TestForegroundOrRefusedTaskLoadsNoRow(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		background, isError bool
	}{
		"foreground": {},
		"refused":    {background: true, isError: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newBackgroundTasksFixture(t)
			x.f.Observe(created("root", taskCall(t, "c1", tc.background)))

			require.Nil(t, x.f.Observe(created("root", taskResult("c1", tc.isError))))
		})
	}
}

func TestLoadingASessionForgetsCallsWhoseResultNeverCame(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.f.Observe(created("root", taskCall(t, "c1", true)))

	require.Nil(t, x.f.Observe(loadSessionMsg{}))

	require.Nil(t, x.f.Observe(created("root", taskResult("c1", false))))
}

func TestLiveBackgroundTaskRoutesThroughUpdate(t *testing.T) {
	t.Parallel()
	u, ws := newSubagentUI(t)
	ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
	assistant := taskCall(t, "c1", true)
	_, cmd := u.Update(created("root", assistant))
	cmdMsgs(cmd)
	item, ok := u.chat.MessageItem("c1").(*chat.AgentToolMessageItem)
	require.True(t, ok)

	_, cmd = u.Update(created("root", taskResult("c1", false)))
	for _, msg := range cmdMsgs(cmd) {
		if _, ok := msg.(backgroundTaskLoadedMsg); ok {
			u.Update(msg)
		}
	}
	require.True(t, item.BackgroundRunning())
	require.Equal(t, "m1$$c1", item.AgentDrillIn())
}

func TestBackgroundTaskResultReplayedAfterASessionLoadFollowsItsChild(t *testing.T) {
	t.Parallel()
	u, _ := newSubagentUI(t)
	assistant := taskCall(t, "c1", true)
	assistant.SessionID = "root"
	_ = u.loadSession("root")
	// The result arrives while the snapshot, which has only the call, is
	// read.
	u.Update(created("root", taskResult("c1", false)))

	u.Update(loadSessionMsg{session: &session.Session{ID: "root"}, messages: []message.Message{assistant}})

	item, ok := u.chat.MessageItem("c1").(*chat.AgentToolMessageItem)
	require.True(t, ok)
	require.True(t, item.BackgroundRunning(), "the feature saw the replayed result and loads the row")
}

// permissionsUIWorkspace has the TUI options the permissions dialog reads.
type permissionsUIWorkspace struct{ *subagentUIWorkspace }

func (permissionsUIWorkspace) Config() *config.Config {
	return &config.Config{Options: &config.Options{TUI: &config.TUIOptions{}}}
}

func TestPermissionPromptNamesTheBackgroundSubagentAboveIt(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		sessionID string
		want      bool
	}{
		"grandchild": {sessionID: "grandchild", want: true},
		"root":       {sessionID: "root"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u, ws := newSubagentUI(t)
			ws.requesters = map[string]string{"grandchild": "fixer-3a2f"}
			u.com.Workspace = permissionsUIWorkspace{ws}
			u.updateLayoutAndSize()

			u.openPermissionsDialog(permission.PermissionRequest{ID: "p", SessionID: tc.sessionID, ToolName: "bash", Input: "ls"})

			view := ansi.Strip(u.View().Content)
			require.Contains(t, view, "Permission Required")
			if tc.want {
				require.Contains(t, view, "Permission Required · fixer-3a2f")
			} else {
				require.NotContains(t, view, "fixer-3a2f")
			}
		})
	}
}

func TestBusyWarningNamesTheBackgroundSubagents(t *testing.T) {
	t.Parallel()
	f := newReloadFixture(t)
	f.ws.busy = true
	require.Equal(t, "Agent is busy, please wait...", infoText(t, f.u.agentBusyWarning()))

	f.ws.background = []agent.BackgroundTask{runningFixer("other")}
	require.Equal(t, "Can't do that while background subagents run (fixer-3a2f); wait for them or cancel them from their drill-in", infoText(t, f.u.agentBusyWarning()))

	f.ws.sessionBusy = map[string]struct{}{"other": {}}
	require.Equal(t, "Agent is busy, please wait...", infoText(t, f.u.agentBusyWarning()), "a parent's own turn is the reason")
}

func infoText(t *testing.T, cmd tea.Cmd) string {
	t.Helper()
	info, ok := cmd().(util.InfoMsg)
	require.True(t, ok)
	return info.Msg
}

func TestBackgroundTaskWhoseRowFailsToLoadStaysRunningAndRetries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := newBackgroundTasksFixture(t)
		x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallRunning, 0)
		x.ws.getErr = errors.New("database is locked")
		assistant := taskCall(t, "c1", true)
		x.f.Observe(created("root", assistant))
		item := x.show(t, assistant, "c1")

		timers := cmdMsgs(tea.Batch(x.handle(t, x.f.Observe(created("root", taskResult("c1", false))))...))

		require.True(t, item.BackgroundRunning(), "a failed read isn't an ended call")
		require.Contains(t, timers, tea.Msg(backgroundTaskResyncMsg{}), "the next resync retries it")

		x.ws.calls["m1$$c1"] = backgroundCall("m1$$c1", session.SubagentCallFailed, time.Now().Unix())
		resync, ok := x.f.HandleMsg(backgroundTaskResyncMsg{})
		require.True(t, ok)
		x.handle(t, resync)

		require.False(t, item.BackgroundRunning())
		require.Contains(t, ansi.Strip(item.Render(120)), "failed")
	})
}
