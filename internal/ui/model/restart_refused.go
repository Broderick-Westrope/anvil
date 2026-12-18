package model

import (
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

const restartRefusedNote = "Anvil is restarting; your prompt will be sent when it's back"

// restartRefusedMsg is a send a restart refused before admitting it, so
// nothing but this window holds it.
type restartRefusedMsg struct {
	sessionID string
	content   string
	input     agent.QueuedInput
}

// HostRestartedMsg tells an attached window its host came back from a
// restart, which takes the sends the old process refused.
type HostRestartedMsg struct{}

// holdRefusedSend parks a refused send until the host is back. During this
// window's own reload it goes back in the editor instead, which the
// reload's handoff carries.
func (m *UI) holdRefusedSend(msg restartRefusedMsg) tea.Cmd {
	if m.reloading || m.queue == nil {
		return m.freezeSend(msg.content, msg.input.Attachments)
	}
	m.queue.holdForRestart(heldSend(msg))
	return util.ReportInfo(restartRefusedNote)
}

// resendHeld sends the held sends still parked, in the order they were
// refused, each once the one before it has been taken.
func (m *UI) resendHeld() tea.Cmd {
	var sends []tea.Cmd
	for _, h := range m.queue.takeHeld() {
		sends = append(sends, m.trackSend(m.runSend(h.sessionID, h.content, h.input)))
	}
	return tea.Sequence(sends...)
}
