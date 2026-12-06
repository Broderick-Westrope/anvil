package dialog

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// QueueID is the identifier for the queue dialog.
const QueueID = "queue"

// QueueView is what the queue dialog shows: the session's queued prompts
// in run order, its parked items, and whether the queue is paused.
type QueueView struct {
	Queued []agent.QueuedItem
	Parked []agent.QueuedInput
	Paused bool
	// HeldByDialog is set when only the open dialog keeps the first queued
	// prompt from starting on an idle session.
	HeldByDialog bool
}

// QueueRef names a row of the queue dialog: a queued prompt by ID, or a
// parked item by index.
type QueueRef struct {
	ID     string
	Parked bool
	Index  int
}

// Actions the queue dialog emits. The UI applies them and hands the
// dialog the resulting view.
type (
	// ActionQueueEdit pulls an item out into the composer.
	ActionQueueEdit struct{ Ref QueueRef }
	// ActionQueueDelete drops an item.
	ActionQueueDelete struct{ Ref QueueRef }
	// ActionQueueMove swaps a queued prompt with a neighbour.
	ActionQueueMove struct {
		ID    string
		Delta int
	}
	// ActionQueuePark moves a queued prompt to the parked items.
	ActionQueuePark struct{ ID string }
	// ActionQueueSendParked sends a parked item.
	ActionQueueSendParked struct{ Index int }
	// ActionQueueSetPaused pauses or resumes the queue, as the user saw
	// it: it carries the state they asked for, not a toggle, so a pause
	// set meanwhile (a failed turn) isn't flipped off by mistake.
	ActionQueueSetPaused struct{ Paused bool }
	// ActionQueueClose closes the queue dialog.
	ActionQueueClose struct{}
	// ActionQueueClear drops every queued prompt, once confirmed.
	ActionQueueClear struct{}
)

// Queue lets the user edit, delete, reorder, park and send the session's
// queued prompts and parked items, and pause the queue.
type Queue struct {
	com      *common.Common
	help     help.Model
	view     QueueView
	selected int
	// confirm is the action waiting for a y/n answer, or nil.
	confirm Action
	// confirmText is the parked prompt a pending delete is about.
	confirmText string
	keyMap      struct {
		UpDown, Next, Previous, Edit, Delete, MoveUp, MoveDown, Park, Send, Pause, Clear, Yes, No, Close key.Binding
	}
}

var _ Dialog = (*Queue)(nil)

// NewQueue creates the queue dialog showing view.
func NewQueue(com *common.Common, view QueueView) *Queue {
	q := &Queue{com: com, view: view}
	q.help = help.New()
	q.help.Styles = com.Styles.DialogHelpStyles()
	q.keyMap.UpDown = key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "choose"))
	q.keyMap.Next = key.NewBinding(key.WithKeys("down", "ctrl+n", "j"))
	q.keyMap.Previous = key.NewBinding(key.WithKeys("up", "ctrl+p", "k"))
	q.keyMap.Edit = key.NewBinding(key.WithKeys("enter", "e"), key.WithHelp("enter", "edit"))
	q.keyMap.Delete = key.NewBinding(key.WithKeys("d", "ctrl+x", "delete"), key.WithHelp("d", "del"))
	q.keyMap.MoveUp = key.NewBinding(key.WithKeys("K", "shift+up"), key.WithHelp("K/J", "move"))
	q.keyMap.MoveDown = key.NewBinding(key.WithKeys("J", "shift+down"))
	q.keyMap.Park = key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "park"))
	q.keyMap.Send = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "send"))
	q.keyMap.Pause = key.NewBinding(key.WithKeys("space"), key.WithHelp("space", "pause"))
	q.keyMap.Clear = key.NewBinding(key.WithKeys("C"), key.WithHelp("C", "clear"))
	q.keyMap.Yes = key.NewBinding(key.WithKeys("y", "Y"), key.WithHelp("y", "clear"))
	q.keyMap.No = key.NewBinding(key.WithKeys("n", "N", "esc"), key.WithHelp("n", "keep"))
	q.keyMap.Close = CloseKey
	return q
}

// ID implements [Dialog].
func (*Queue) ID() string { return QueueID }

// SetView replaces what the dialog shows, keeping the selection on the
// same queued prompt when it's still there, or the same parked row.
func (q *Queue) SetView(view QueueView) {
	ref, ok := q.selectedRef()
	q.view = view
	if _, clearing := q.confirm.(ActionQueueClear); clearing && len(view.Queued) == 0 {
		q.confirm = nil
	}
	if del, deleting := q.confirm.(ActionQueueDelete); deleting {
		// Views arrive on every tick; the question stands while its parked
		// prompt is still the one at that row.
		i := del.Ref.Index
		if i >= len(view.Parked) || view.Parked[i].Text != q.confirmText {
			q.confirm = nil
		}
	}
	switch {
	case ok && ref.Parked:
		q.selected = len(view.Queued) + ref.Index
	case ok:
		for i, item := range view.Queued {
			if item.ID == ref.ID {
				q.selected = i
				return
			}
		}
	}
	q.selected = min(q.selected, max(q.rowCount()-1, 0))
}

func (q *Queue) rowCount() int { return len(q.view.Queued) + len(q.view.Parked) }

// selectedRef is the row under the selection, if there is one.
func (q *Queue) selectedRef() (QueueRef, bool) {
	switch {
	case q.selected < len(q.view.Queued):
		return QueueRef{ID: q.view.Queued[q.selected].ID}, true
	case q.selected < q.rowCount():
		return QueueRef{Parked: true, Index: q.selected - len(q.view.Queued)}, true
	}
	return QueueRef{}, false
}

// HandleMsg implements [Dialog].
func (q *Queue) HandleMsg(msg tea.Msg) Action {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	if q.confirm != nil {
		action := q.confirm
		q.confirm = nil
		if key.Matches(keyMsg, q.keyMap.Yes) {
			return action
		}
		return nil
	}
	switch {
	case key.Matches(keyMsg, q.keyMap.Clear):
		q.AskClear()
		return nil
	case key.Matches(keyMsg, q.keyMap.Close):
		return ActionQueueClose{}
	case key.Matches(keyMsg, q.keyMap.Pause):
		if len(q.view.Queued) == 0 {
			return nil
		}
		return ActionQueueSetPaused{Paused: !q.view.Paused}
	case key.Matches(keyMsg, q.keyMap.Next):
		if n := q.rowCount(); n > 0 {
			q.selected = (q.selected + 1) % n
		}
		return nil
	case key.Matches(keyMsg, q.keyMap.Previous):
		if n := q.rowCount(); n > 0 {
			q.selected = (q.selected - 1 + n) % n
		}
		return nil
	}
	ref, ok := q.selectedRef()
	if !ok {
		return nil
	}
	switch {
	case key.Matches(keyMsg, q.keyMap.Edit):
		return ActionQueueEdit{Ref: ref}
	case key.Matches(keyMsg, q.keyMap.Delete):
		if ref.Parked {
			// Nothing safer sits below a parked prompt, so ask first.
			q.confirm = ActionQueueDelete{Ref: ref}
			q.confirmText = q.view.Parked[ref.Index].Text
			return nil
		}
		return ActionQueueDelete{Ref: ref}
	case ref.Parked:
		// Sending has its own key, so a park meant for a queued row can't
		// send a note by mistake.
		if key.Matches(keyMsg, q.keyMap.Send) {
			return ActionQueueSendParked{Index: ref.Index}
		}
		return nil
	case key.Matches(keyMsg, q.keyMap.Park):
		return ActionQueuePark{ID: ref.ID}
	case key.Matches(keyMsg, q.keyMap.MoveUp):
		return ActionQueueMove{ID: ref.ID, Delta: -1}
	case key.Matches(keyMsg, q.keyMap.MoveDown):
		return ActionQueueMove{ID: ref.ID, Delta: 1}
	}
	return nil
}

// AskClear asks before clearing every queued prompt, if there are any.
func (q *Queue) AskClear() {
	if len(q.view.Queued) > 0 {
		q.confirm = ActionQueueClear{}
	}
}

// queueRowKind says how a row of the dialog is drawn.
type queueRowKind int

const (
	queueRowItem queueRowKind = iota
	queueRowSelected
	queueRowHeading
)

// queueRow is one line of the dialog.
type queueRow struct {
	text string
	kind queueRowKind
}

// rows renders the dialog's lines as plain text, each cut to width.
func (q *Queue) rows(width int) []queueRow {
	heading := "Queued"
	switch {
	case q.view.Paused:
		heading += " (paused)"
	case q.view.HeldByDialog:
		heading += " (starts when closed)"
	}
	switch q.confirm.(type) {
	case ActionQueueClear:
		heading = "Clear " + common.Count(len(q.view.Queued), "queued prompt") + "? y/n"
	case ActionQueueDelete:
		heading = "Delete this parked prompt? y/n"
	}
	rows := []queueRow{{text: heading, kind: queueRowHeading}}
	if len(q.view.Queued) == 0 {
		rows = append(rows, queueRow{text: "  Nothing queued"})
	}
	item := func(i int, input agent.QueuedInput) queueRow {
		row := queueRow{text: "  "}
		if i == q.selected {
			row = queueRow{text: "> ", kind: queueRowSelected}
		}
		text := strings.Join(strings.Fields(input.Text), " ")
		var carries []string
		if n := len(input.Attachments); n > 0 {
			carries = append(carries, common.Count(n, "file"))
		}
		if n := len(input.Skills); n > 0 {
			carries = append(carries, common.Count(n, "skill"))
		}
		switch {
		case text == "":
			text = "(" + strings.Join(carries, ", ") + ")"
		case len(carries) > 0:
			text += " (+" + strings.Join(carries, ", ") + ")"
		}
		row.text = ansi.Truncate(row.text+text, width, "…")
		return row
	}
	for i, it := range q.view.Queued {
		rows = append(rows, item(i, it.Input))
	}
	if len(q.view.Parked) > 0 {
		rows = append(rows, queueRow{}, queueRow{text: "Parked", kind: queueRowHeading})
		for i, input := range q.view.Parked {
			rows = append(rows, item(len(q.view.Queued)+i, input))
		}
	}
	return rows
}

// visibleRows cuts rows to at most height lines, keeping the selected row
// in view and saying how many are hidden above and below.
func visibleRows(rows []queueRow, height int) []queueRow {
	if height <= 0 || len(rows) <= height {
		return rows
	}
	selected := slices.IndexFunc(rows, func(r queueRow) bool { return r.kind == queueRowSelected })
	// Two lines go to the "more" notes.
	span := max(height-2, 1)
	start := min(max(selected-span/2, 0), len(rows)-span)
	end := start + span
	out := []queueRow{{text: fmt.Sprintf("  ↑ %d more", start), kind: queueRowHeading}}
	out = append(out, rows[start:end]...)
	return append(out, queueRow{text: fmt.Sprintf("  ↓ %d more", len(rows)-end), kind: queueRowHeading})
}

// Draw implements [Dialog].
func (q *Queue) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := q.com.Styles
	width := max(0, min(defaultDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()
	rc := NewRenderContext(t, width)
	rc.Title = "Queue"
	rc.Help = renderDialogHelp(t, &q.help, q, innerWidth)
	chrome := t.Dialog.View.GetVerticalFrameSize() + t.Dialog.Title.GetVerticalFrameSize() +
		titleContentHeight + lipgloss.Height(rc.Help)
	styles := map[queueRowKind]lipgloss.Style{
		queueRowItem:     t.Dialog.NormalItem,
		queueRowSelected: t.Dialog.SelectedItem,
		queueRowHeading:  t.Dialog.SecondaryText,
	}
	var rendered []string
	for _, row := range visibleRows(q.rows(max(innerWidth-2, 0)), area.Dy()-chrome) {
		rendered = append(rendered, styles[row.kind].Render(row.text))
	}
	rc.AddPart(lipgloss.JoinVertical(lipgloss.Left, rendered...))
	DrawCenter(scr, area, rc.Render())
	return nil
}

// ShortHelp implements [help.KeyMap].
func (q *Queue) ShortHelp() []key.Binding {
	if q.confirm != nil {
		return []key.Binding{q.keyMap.Yes, q.keyMap.No}
	}
	pause := q.keyMap.Pause
	if q.view.Paused {
		pause.SetHelp("space", "resume")
	}
	park, move := q.keyMap.Park, q.keyMap.MoveUp
	if ref, ok := q.selectedRef(); ok && ref.Parked {
		park, move = q.keyMap.Send, key.Binding{}
	}
	if len(q.view.Queued) == 0 {
		pause = key.Binding{}
	}
	return []key.Binding{q.keyMap.Edit, q.keyMap.Delete, move, park, pause, q.keyMap.Clear}
}

// FullHelp implements [help.KeyMap].
func (q *Queue) FullHelp() [][]key.Binding {
	return [][]key.Binding{q.ShortHelp(), {q.keyMap.UpDown, q.keyMap.Close}}
}
