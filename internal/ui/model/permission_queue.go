package model

import (
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
)

type promptQueue struct {
	waiting []permission.PermissionRequest
}

func (q *promptQueue) push(p permission.PermissionRequest) {
	if i := q.index(p.ID); i >= 0 {
		q.waiting[i] = p
		return
	}
	q.waiting = append(q.waiting, p)
}

func (q *promptQueue) update(p permission.PermissionRequest) {
	if i := q.index(p.ID); i >= 0 {
		q.waiting[i] = p
	}
}

func (q *promptQueue) remove(id string) {
	q.waiting = slices.DeleteFunc(q.waiting, func(p permission.PermissionRequest) bool { return p.ID == id })
}

func (q *promptQueue) pop() (permission.PermissionRequest, bool) {
	if len(q.waiting) == 0 {
		return permission.PermissionRequest{}, false
	}
	p := q.waiting[0]
	q.waiting = q.waiting[1:]
	return p, true
}

func (q *promptQueue) index(id string) int {
	return slices.IndexFunc(q.waiting, func(p permission.PermissionRequest) bool { return p.ID == id })
}

func (m *UI) shownPromptID() string {
	if d, ok := m.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions); ok {
		return d.RequestID()
	}
	return ""
}

func (m *UI) showPrompt(p permission.PermissionRequest) {
	if shown := m.shownPromptID(); shown != "" && shown != p.ID {
		m.prompts.push(p)
		return
	}
	m.openPermissionsDialog(p)
}

func (m *UI) endPrompt(id string) {
	m.prompts.remove(id)
	if m.shownPromptID() != id {
		return
	}
	m.dialog.CloseDialog(dialog.PermissionsID)
	m.showNextPrompt()
}

func (m *UI) showNextPrompt() {
	if p, ok := m.prompts.pop(); ok {
		m.openPermissionsDialog(p)
	}
}
