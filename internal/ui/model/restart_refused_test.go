package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

// settleSends runs cmd and feeds each send's outcome back through Update,
// returning the status messages.
func (f *uiFixture) settleSends(cmd tea.Cmd) []util.InfoMsg {
	var infos []util.InfoMsg
	queue := cmdMsgs(cmd)
	for len(queue) > 0 {
		msg := queue[0]
		queue = queue[1:]
		switch msg := msg.(type) {
		case util.InfoMsg:
			infos = append(infos, msg)
		case sendDoneMsg, restartRefusedMsg:
			_, next := f.u.Update(msg)
			queue = append(queue, cmdMsgs(next)...)
		}
	}
	return infos
}

func (f *uiFixture) send(text string) []util.InfoMsg {
	f.u.focus = uiFocusEditor
	f.u.textarea.SetValue(text)
	_, cmd := f.u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	return f.settleSends(cmd)
}

func TestAPromptARestartRefusesIsParkedAndSentOnceTheHostIsBack(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.ws.runErr = workspace.ErrRestartRefused

	infos := append(f.send("first"), f.send("second")...)

	require.Contains(t, infos, util.InfoMsg{Type: util.InfoTypeInfo, Msg: restartRefusedNote})
	require.Equal(t, []agent.QueuedInput{{Text: "first"}, {Text: "second"}}, f.u.queue.Parked("sess-1"))
	f.ws.runErr = nil
	f.ws.runs = nil

	_, cmd := f.u.Update(HostRestartedMsg{})
	f.settleSends(cmd)

	require.Equal(t, []string{"first", "second"}, f.ws.runs)
	require.Empty(t, f.u.queue.Parked("sess-1"))
}

func TestAHeldPromptTheUserAlreadyDroppedIsntSent(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.ws.runErr = workspace.ErrRestartRefused
	f.send("first")
	f.u.queue.dropParked("sess-1", 0)
	f.ws.runErr = nil
	f.ws.runs = nil

	_, cmd := f.u.Update(HostRestartedMsg{})
	f.settleSends(cmd)

	require.Empty(t, f.ws.runs)
}

func TestAPromptARestartRefusesDuringThisWindowsReloadGoesBackToTheEditor(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.ws.runErr = workspace.ErrRestartRefused
	f.u.focus = uiFocusEditor
	f.u.textarea.SetValue("late")
	_, cmd := f.u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	f.u.reloading = true

	f.settleSends(cmd)

	require.Equal(t, "late", f.u.textarea.Value(), "the reload's handoff carries the draft")
	require.Empty(t, f.u.queue.Parked("sess-1"))
}

func TestAPromptRefusedBeforeARestartThatHasAlreadyFinishedIsSentAtOnce(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.ws.runErr = workspace.ErrRestartRefused
	f.u.focus = uiFocusEditor
	f.u.textarea.SetValue("late")
	_, cmd := f.u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	refusals := cmdMsgs(cmd)
	f.ws.runErr = nil
	f.ws.runs = nil
	_, restarted := f.u.Update(HostRestartedMsg{})
	f.settleSends(restarted)

	f.settleSends(func() tea.Msg {
		var replay []tea.Cmd
		for _, msg := range refusals {
			replay = append(replay, func() tea.Msg { return msg })
		}
		return tea.BatchMsg(replay)
	})

	require.Equal(t, []string{"late"}, f.ws.runs)
	require.Empty(t, f.u.queue.Parked("sess-1"))
}

func TestAPromptARestartRefusedIsSentOnceAReexecReattaches(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.u.SetReloadHandoff("", map[string][]reload.ParkedItem{"sess-1": {
		{Text: "kept parked"},
		{Text: "later", Held: true, Sent: "rendered later"},
	}}, "Reloaded", nil)

	f.settleSends(f.u.applyReloadHandoff())

	require.Equal(t, []string{"rendered later"}, f.ws.runs)
	require.Equal(t, []agent.QueuedInput{{Text: "kept parked"}}, f.u.queue.Parked("sess-1"))
}
