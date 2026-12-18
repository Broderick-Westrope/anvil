package model

import (
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
)

// promptQueue holds the permission prompts waiting behind the one the
// dialog shows, oldest first: different session trees prompt at once, and
// the dialog shows one prompt at a time.
type promptQueue struct {
	waiting []permission.PermissionRequest
}

// push queues p, or replaces its queued copy.
func (q *promptQueue) push(p permission.PermissionRequest) {
	if i := q.index(p.ID); i >= 0 {
		q.waiting[i] = p
		return
	}
	q.waiting = append(q.waiting, p)
}

// update replaces p's queued copy, if it is queued.
func (q *promptQueue) update(p permission.PermissionRequest) {
	if i := q.index(p.ID); i >= 0 {
		q.waiting[i] = p
	}
}

func (q *promptQueue) remove(id string) {
	q.waiting = slices.DeleteFunc(q.waiting, func(p permission.PermissionRequest) bool { return p.ID == id })
}

// pop takes the oldest queued prompt.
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

// shownPromptID returns the prompt the permissions dialog shows, or "".
func (m *UI) shownPromptID() string {
	if d, ok := m.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions); ok {
		return d.RequestID()
	}
	return ""
}

// showPrompt shows p, or queues it behind the prompt already shown.
func (m *UI) showPrompt(p permission.PermissionRequest) {
	if shown := m.shownPromptID(); shown != "" && shown != p.ID {
		m.prompts.push(p)
		return
	}
	m.openPermissionsDialog(p)
}

// endPrompt forgets prompt id, which was answered or is no longer for
// this window, and shows the next one if the dialog showed it.
func (m *UI) endPrompt(id string) {
	m.prompts.remove(id)
	if m.shownPromptID() != id {
		return
	}
	m.dialog.CloseDialog(dialog.PermissionsID)
	m.showNextPrompt()
}

// showNextPrompt shows the oldest queued prompt, if any.
func (m *UI) showNextPrompt() {
	if p, ok := m.prompts.pop(); ok {
		m.openPermissionsDialog(p)
	}
}
