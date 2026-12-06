package model

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

const (
	// pillHeightWithBorder is the height of a pill including its border.
	pillHeightWithBorder = 3
	// maxTaskDisplayLength is the maximum length of a task name in the pill.
	maxTaskDisplayLength = 40
	// maxQueueDisplayLength is the maximum length of a queue item in the list.
	maxQueueDisplayLength = 60
)

// pillSection represents which section of the pills panel is focused.
type pillSection int

const (
	pillSectionTodos pillSection = iota
	pillSectionQueue
)

// hasIncompleteTodos returns true if there are any non-completed todos.
func hasIncompleteTodos(todos []session.Todo) bool {
	return session.HasIncompleteTodos(todos)
}

// hasInProgressTodo returns true if there is at least one in-progress todo.
func hasInProgressTodo(todos []session.Todo) bool {
	for _, todo := range todos {
		if todo.Status == session.TodoStatusInProgress {
			return true
		}
	}
	return false
}

// queuePill renders the queue count pill with gradient triangles. Pills always
// render with a border; focus within the expanded panel is conveyed by the list
// shown below the pills, not by hiding a pill's border.
func queuePill(queue int, paused bool, parked int, t *styles.Styles) string {
	if queue <= 0 && parked <= 0 {
		return ""
	}
	triangles := styles.ForegroundGrad(t.Pills.QueueIconBase, "▶▶▶▶▶▶▶▶▶", false, t.Pills.QueueGradFromColor, t.Pills.QueueGradToColor)
	if n := max(queue, 1); n < len(triangles) {
		triangles = triangles[:n]
	}

	var parts []string
	if queue > 0 {
		parts = append(parts, fmt.Sprintf("%d Queued", queue))
		if paused {
			parts = append(parts, "paused")
		}
		if parked > 0 {
			parts = append(parts, fmt.Sprintf("%d Parked", parked))
		}
	} else {
		parts = append(parts, fmt.Sprintf("%d Parked", parked))
	}
	text := t.Pills.QueueLabel.Render(strings.Join(parts, " · "))
	content := fmt.Sprintf("%s %s", strings.Join(triangles, ""), text)
	return t.Pills.Focused.Render(content)
}

// todoPill renders the todo progress pill with optional spinner and task name.
func todoPill(todos []session.Todo, spinnerView string, panelFocused bool, t *styles.Styles) string {
	if !hasIncompleteTodos(todos) {
		return ""
	}

	completed := 0
	var currentTodo *session.Todo
	for i := range todos {
		switch todos[i].Status {
		case session.TodoStatusCompleted:
			completed++
		case session.TodoStatusInProgress:
			if currentTodo == nil {
				currentTodo = &todos[i]
			}
		}
	}

	total := len(todos)

	label := t.Pills.TodoLabel.Render("To-Do")
	progress := t.Pills.TodoProgress.Render(fmt.Sprintf("%d/%d", completed, total))

	var content string
	if panelFocused {
		content = fmt.Sprintf("%s %s", label, progress)
	} else if currentTodo != nil {
		taskText := currentTodo.Content
		if currentTodo.ActiveForm != "" {
			taskText = currentTodo.ActiveForm
		}
		if ansi.StringWidth(taskText) > maxTaskDisplayLength {
			taskText = ansi.Truncate(taskText, maxTaskDisplayLength-1, "…")
		}
		task := t.Pills.TodoCurrentTask.Render(taskText)
		content = fmt.Sprintf("%s %s %s  %s", spinnerView, label, progress, task)
	} else {
		content = fmt.Sprintf("%s %s", label, progress)
	}

	return t.Pills.Focused.Render(content)
}

// todoList renders the expanded todo list.
func todoList(sessionTodos []session.Todo, spinnerView string, t *styles.Styles, width int) string {
	return chat.FormatTodosList(t, sessionTodos, spinnerView, width)
}

// queueList renders the expanded queue items list: the queued prompts,
// then the parked items.
func queueList(queued []agent.QueuedItem, parked []agent.QueuedInput, t *styles.Styles) string {
	var queueItems []string
	for _, item := range queued {
		queueItems = append(queueItems, item.Input.Text)
	}
	for _, input := range parked {
		queueItems = append(queueItems, "parked: "+input.Text)
	}
	if len(queueItems) == 0 {
		return ""
	}

	var lines []string
	for _, item := range queueItems {
		text := strings.Join(strings.Fields(item), " ")
		if ansi.StringWidth(text) > maxQueueDisplayLength {
			text = ansi.Truncate(text, maxQueueDisplayLength-1, "…")
		}
		prefix := t.Pills.QueueItemPrefix.Render() + " "
		lines = append(lines, prefix+t.Pills.QueueItemText.Render(text))
	}

	return strings.Join(lines, "\n")
}

// hasQueuePill reports whether the pills session has queued prompts or
// parked items to show.
func (m *UI) hasQueuePill() bool {
	ps := m.pillsSession()
	return ps != nil && (m.promptQueue > 0 || len(m.queue.Parked(ps.ID)) > 0)
}

// togglePillsExpanded toggles the pills panel expansion state.
func (m *UI) togglePillsExpanded() tea.Cmd {
	if m.pillsSession() == nil {
		return nil
	}
	hasPills := hasIncompleteTodos(m.pillsSession().Todos) || m.hasQueuePill()
	if !hasPills {
		return nil
	}
	m.pillsExpanded = !m.pillsExpanded
	if m.pillsExpanded {
		if hasIncompleteTodos(m.pillsSession().Todos) {
			m.focusedPillSection = pillSectionTodos
		} else {
			m.focusedPillSection = pillSectionQueue
		}
	}
	m.updateLayoutAndSize()

	// Make sure to follow scroll if follow is enabled when toggling pills.
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}

	return nil
}

// switchPillSection changes focus between todo and queue sections.
func (m *UI) switchPillSection(dir int) tea.Cmd {
	if !m.pillsExpanded || m.pillsSession() == nil {
		return nil
	}
	hasIncompleteTodos := hasIncompleteTodos(m.pillsSession().Todos)
	hasQueue := m.hasQueuePill()

	if dir < 0 && m.focusedPillSection == pillSectionQueue && hasIncompleteTodos {
		m.focusedPillSection = pillSectionTodos
		m.updateLayoutAndSize()
		return nil
	}
	if dir > 0 && m.focusedPillSection == pillSectionTodos && hasQueue {
		m.focusedPillSection = pillSectionQueue
		m.updateLayoutAndSize()
		return nil
	}
	return nil
}

// effectiveFocusedSection returns the pill section that should be treated as
// focused for rendering. The stored focusedPillSection can go stale when its
// section loses all content (for example todos complete while the panel is open,
// or it defaults to todos before any todos exist). In that case we fall through
// to whichever section still has content so the expanded list stays populated.
func (m *UI) effectiveFocusedSection() pillSection {
	hasIncomplete := hasIncompleteTodos(m.pillsSession().Todos)
	hasQueue := m.hasQueuePill()
	switch m.focusedPillSection {
	case pillSectionQueue:
		if hasQueue {
			return pillSectionQueue
		}
		if hasIncomplete {
			return pillSectionTodos
		}
	default: // pillSectionTodos
		if hasIncomplete {
			return pillSectionTodos
		}
		if hasQueue {
			return pillSectionQueue
		}
	}
	return m.focusedPillSection
}

// pillsAreaHeight calculates the total height needed for the pills area.
func (m *UI) pillsAreaHeight() int {
	if m.pillsSession() == nil {
		return 0
	}
	hasIncomplete := hasIncompleteTodos(m.pillsSession().Todos)
	hasQueue := m.hasQueuePill()
	hasPills := hasIncomplete || hasQueue
	if !hasPills {
		return 0
	}

	pillsAreaHeight := pillHeightWithBorder
	if m.pillsExpanded {
		switch m.effectiveFocusedSection() {
		case pillSectionTodos:
			if hasIncomplete {
				pillsAreaHeight += len(m.pillsSession().Todos)
			}
		case pillSectionQueue:
			if hasQueue {
				pillsAreaHeight += m.promptQueue + len(m.queue.Parked(m.pillsSession().ID))
			}
		}
	}
	return pillsAreaHeight
}

// renderPills renders the pills panel and stores it in m.pillsView.
func (m *UI) renderPills() {
	m.pillsView = ""
	if m.pillsSession() == nil {
		return
	}

	width := m.layout.pills.Dx()
	if width <= 0 {
		return
	}

	paddingLeft := 3
	contentWidth := max(width-paddingLeft, 0)

	t := m.com.Styles

	hasIncomplete := hasIncompleteTodos(m.pillsSession().Todos)
	hasQueue := m.hasQueuePill()
	parked := m.queue.Parked(m.pillsSession().ID)

	if !hasIncomplete && !hasQueue {
		return
	}

	effective := m.effectiveFocusedSection()
	todosFocused := m.pillsExpanded && effective == pillSectionTodos

	inProgressIcon := t.Tool.TodoInProgressIcon.Render(styles.SpinnerIcon)
	if m.todoIsSpinning {
		inProgressIcon = m.todoSpinner.View()
	}

	var pills []string
	if hasIncomplete {
		pills = append(pills, todoPill(m.pillsSession().Todos, inProgressIcon, m.pillsExpanded, t))
	}
	if hasQueue {
		pills = append(pills, queuePill(m.promptQueue, m.queuePaused, len(parked), t))
	}

	var expandedList string
	if m.pillsExpanded {
		if todosFocused && hasIncomplete {
			expandedList = todoList(m.pillsSession().Todos, inProgressIcon, t, contentWidth)
		} else if hasQueue {
			// Todos aren't shown, so a queue has the focus.
			var queued []agent.QueuedItem
			if m.com != nil && m.com.Workspace != nil && m.com.Workspace.AgentIsReady() {
				queued = m.com.Workspace.AgentQueuedItems(m.pillsSession().ID)
			}
			expandedList = queueList(queued, parked, t)
		}
	}

	if len(pills) == 0 {
		return
	}

	pillsRow := lipgloss.JoinHorizontal(lipgloss.Top, pills...)

	helpDesc := "open"
	if m.pillsExpanded {
		helpDesc = "close"
	}
	helpKey := t.Pills.HelpKey.Render("ctrl+t")
	helpText := t.Pills.HelpText.Render(helpDesc)
	helpHint := lipgloss.JoinHorizontal(lipgloss.Center, helpKey, " ", helpText)
	if (m.pillsExpanded || m.queuePaused) && hasQueue {
		helpHint = lipgloss.JoinHorizontal(lipgloss.Center, helpHint, "  ",
			t.Pills.HelpKey.Render("alt+q"), " ", t.Pills.HelpText.Render("edit queue"))
	}
	pillsRow = lipgloss.JoinHorizontal(lipgloss.Center, pillsRow, " ", helpHint)

	pillsArea := pillsRow
	if expandedList != "" {
		pillsArea = lipgloss.JoinVertical(lipgloss.Left, pillsRow, expandedList)
	}

	m.pillsView = t.Pills.Area.MaxWidth(width).PaddingLeft(paddingLeft).Render(pillsArea)
}

// syncQueue runs after every update: it ends an edit the composer no
// longer holds, releases a closed queue dialog's hold, then reads the
// pills session's queue count and pause from admission. It runs idle or
// not, since a paused queue waits on an idle session and a queue action
// may be the last message for a while.
func (m *UI) syncQueue() {
	signal := m.currentComposerSignal()
	m.queue.ComposerChanged(signal.sessionID, signal.hasDraft)
	m.queue.SyncDialog()
	ps := m.pillsSession()
	if ps == nil || !m.com.Workspace.AgentIsReady() {
		return
	}
	queueSize := m.com.Workspace.AgentQueuedPrompts(ps.ID)
	paused := queueSize > 0 && m.com.Workspace.AgentQueuePaused(ps.ID)
	if queueSize != m.promptQueue || paused != m.queuePaused {
		m.promptQueue, m.queuePaused = queueSize, paused
		m.updateLayoutAndSize()
	}
}
