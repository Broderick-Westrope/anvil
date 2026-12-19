package model

import (
	"context"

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
	// era is UI.hostEra when the send went out.
	era *hostEra
}

// hostEra is one stretch of a host between restarts; a new one starts
// whenever the host comes back.
type hostEra struct{ _ byte }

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
	if msg.era != m.hostEra {
		return m.trackSend(m.runSend(context.Background(), msg.sessionID, msg.content, msg.input))
	}
	m.queue.holdForRestart(heldSend{sessionID: msg.sessionID, content: msg.content, input: msg.input})
	return util.ReportInfo(restartRefusedNote)
}

// resendHeld notes the host is back from a restart and sends the held
// sends still parked, in the order they were refused, each once the one
// before it has been taken.
func (m *UI) resendHeld() tea.Cmd {
	m.hostEra = &hostEra{}
	var sends []tea.Cmd
	for _, h := range m.queue.takeHeld() {
		sends = append(sends, m.trackSend(m.runSend(context.Background(), h.sessionID, h.content, h.input)))
	}
	return tea.Sequence(sends...)
}
