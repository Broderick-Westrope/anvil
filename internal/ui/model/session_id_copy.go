package model

import (
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
)

// sessionIDCopy offers palette commands that copy the current session's
// ID, or the shell command that resumes it, so another session or a note
// can point at it.
type sessionIDCopy struct {
	host featureHost
	com  *common.Common
}

func newSessionIDCopy(host featureHost, com *common.Common) *sessionIDCopy {
	return &sessionIDCopy{host: host, com: com}
}

// actionCopySessionText copies text and reports notice.
type actionCopySessionText struct {
	text   string
	notice string
}

// PaletteEntries implements paletteFeature.
func (s *sessionIDCopy) PaletteEntries() []*dialog.CommandItem {
	id := s.host.SessionID()
	if id == "" {
		return nil
	}
	resume := session.ResumeCommand(id)
	if s.com.Workspace != nil && s.com.Workspace.ChiefSessionID() == id {
		resume = session.ChiefResumeCommand
	}
	return []*dialog.CommandItem{
		dialog.NewCommandItem(s.com.Styles, "copy_session_id", "Copy session ID", "", actionCopySessionText{text: id, notice: "Copied session ID"}),
		dialog.NewCommandItem(s.com.Styles, "copy_resume_command", "Copy resume command", "", actionCopySessionText{text: resume, notice: "Copied resume command"}),
	}
}

// HandleAction implements feature.
func (s *sessionIDCopy) HandleAction(action dialog.Action) (tea.Cmd, bool) {
	copyAction, ok := action.(actionCopySessionText)
	if !ok {
		return nil, false
	}
	s.host.Dialogs().CloseDialog(dialog.CommandsID)
	return common.CopyToClipboard(copyAction.text, copyAction.notice), true
}

// Observe implements feature.
func (*sessionIDCopy) Observe(tea.Msg) tea.Cmd { return nil }

// HandleMsg implements feature.
func (*sessionIDCopy) HandleMsg(tea.Msg) (tea.Cmd, bool) { return nil, false }

// HandleKey implements feature.
func (*sessionIDCopy) HandleKey(tea.KeyPressMsg) (tea.Cmd, bool) { return nil, false }
