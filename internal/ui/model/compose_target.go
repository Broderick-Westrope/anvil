package model

import (
	"context"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// composeTargetID returns the ID of the session the editor sends to: the
// root session, while the editor is shown. It's "" in a drill-in, where
// the editor is hidden, and before there's a session.
func (m *UI) composeTargetID() string {
	if m.isDrilledIn() || !m.hasSession() {
		return ""
	}
	return m.session.ID
}

// composerDraft is a message being written to the root session.
type composerDraft struct {
	text        string
	attachments attachments.Draft
}

// syncDraft puts the root session's unsent draft, text and attachments,
// aside while a drill-in hides the editor, and back once it's shown again,
// ahead of anything put in the hidden editor meanwhile, such as steers a
// subagent handed back. A stashed draft belongs to the root session it was
// written in; once the root is another session, it's dropped rather than
// turning up there.
func (m *UI) syncDraft() {
	rootID := ""
	if m.hasSession() {
		rootID = m.session.ID
	}
	if rootID != m.draftRoot {
		m.stashedDraft = nil
		m.draftRoot = rootID
	}
	drilled := m.isDrilledIn()
	if drilled == m.draftStashed {
		return
	}
	m.draftStashed = drilled
	if drilled {
		draft := composerDraft{text: m.textarea.Value()}
		if m.attachments != nil {
			draft.attachments = m.attachments.Take()
		}
		m.stashedDraft = &draft
		m.setEditorText("")
		return
	}
	draft := m.stashedDraft
	m.stashedDraft = nil
	if draft == nil {
		return
	}
	text := draft.text
	if added := m.textarea.Value(); added != "" {
		if text != "" {
			text += "\n\n"
		}
		text += added
	}
	m.setEditorText(text)
	if m.attachments != nil {
		m.attachments.Put(draft.attachments)
	}
}

// setEditorText replaces the editor's text, relaying out if its height
// changed.
func (m *UI) setEditorText(text string) {
	prevHeight := m.textarea.Height()
	m.textarea.SetValue(text)
	if m.textarea.Height() != prevHeight {
		m.updateLayoutAndSize()
	}
}

// isTargetBusy reports whether the session the editor sends to is busy.
func (m *UI) isTargetBusy() bool {
	return m.isBusy(m.composeTargetID())
}

func (m *UI) isBusy(sessionID string) bool {
	return sessionID != "" && m.com.Workspace.AgentIsReady() && m.com.Workspace.AgentIsSessionBusy(sessionID)
}

// pillsSession is the session whose todos and queued prompts the pills
// show: the root session, and none while the editor is hidden.
func (m *UI) pillsSession() *session.Session {
	if m.composeTargetID() == "" {
		return nil
	}
	return m.session
}

// isRootBusy reports whether the user's own session has work in flight.
// Work in other sessions doesn't stop the user from using their own.
func (m *UI) isRootBusy() bool {
	return m.hasSession() && m.isBusy(m.session.ID)
}

// prepareSend gets the root session ready for a message. It returns the
// session's ID, the commands that preparing it needs, and a refusal,
// non-nil when nothing is sent. The session may need creating, and gets
// the pending branch and the file reads it carries.
func (m *UI) prepareSend() (string, []tea.Cmd, tea.Cmd) {
	if m.pendingBranch != nil {
		m.branchReturn = m.pendingBranch
		m.pendingBranch = nil
	}
	loadCmd, err := m.ensureSession()
	if err != nil {
		return "", nil, util.ReportError(err)
	}
	cmds := []tea.Cmd{loadCmd}
	ctx := context.Background()
	ws, reads, id := m.com.Workspace, m.sessionFileReads, m.session.ID
	cmds = append(cmds, func() tea.Msg {
		for _, path := range reads {
			ws.FileTrackerRecordRead(ctx, id, path)
			ws.LSPStart(ctx, path)
		}
		return nil
	})
	return id, cmds, nil
}

// cancelTargetID is the session Esc and Ctrl+C cancel: the user's own
// session, whose turn runs the subagents opened from it.
func (m *UI) cancelTargetID() string {
	if m.hasSession() {
		return m.session.ID
	}
	return ""
}
