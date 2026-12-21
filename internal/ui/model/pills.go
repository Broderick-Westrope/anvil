package model

import (
	"fmt"
	"slices"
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
	pillSectionAsks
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
	triangles = triangles[:min(max(queue, 1), len(triangles))]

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

// todoPill renders the todo progress pill under name, with the task name
// and, unless spinnerView is empty, a spinner before them.
func todoPill(todos []session.Todo, name, spinnerView string, panelFocused bool, t *styles.Styles) string {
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

	label := t.Pills.TodoLabel.Render(name)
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
		content = fmt.Sprintf("%s %s  %s", label, progress, task)
		if spinnerView != "" {
			content = spinnerView + " " + content
		}
	} else {
		content = fmt.Sprintf("%s %s", label, progress)
	}

	return t.Pills.Focused.Render(content)
}

func asksPill(asks []session.LeadQuestion, panelFocused bool, t *styles.Styles) string {
	noun := "asks"
	if len(asks) == 1 {
		noun = "ask"
	}
	content := t.Pills.TodoLabel.Render(fmt.Sprintf("%d %s", len(asks), noun))
	if !panelFocused {
		content += t.Pills.TodoProgress.Render(" · ") + t.Pills.TodoCurrentTask.Render(askLine(asks[0], maxTaskDisplayLength))
	}
	return t.Pills.Focused.Render(content)
}

func askLine(q session.LeadQuestion, maxWidth int) string {
	text := fmt.Sprintf("q%d %s", q.ID, firstLine(q.Body))
	if ansi.StringWidth(text) > maxWidth {
		text = ansi.Truncate(text, maxWidth-1, "…")
	}
	return text
}

func asksList(asks []session.LeadQuestion, t *styles.Styles) string {
	lines := make([]string, 0, len(asks))
	for _, q := range asks {
		prefix := t.Pills.QueueItemPrefix.Render() + " "
		lines = append(lines, prefix+t.Pills.QueueItemText.Render(askLine(q, maxQueueDisplayLength)))
	}
	return strings.Join(lines, "\n")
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

func (m *UI) chiefAsks() []session.LeadQuestion {
	if !m.pillsAreChiefs() {
		return nil
	}
	return m.features.leads.asks
}

// pillsAreChiefs reports whether the pills session is this window's chief.
func (m *UI) pillsAreChiefs() bool {
	leads := m.features.leads
	ps := m.pillsSession()
	return leads != nil && ps != nil && ps.ID == leads.chief()
}

func (m *UI) pillSections() []pillSection {
	ps := m.pillsSession()
	if ps == nil {
		return nil
	}
	var sections []pillSection
	if hasIncompleteTodos(ps.Todos) {
		sections = append(sections, pillSectionTodos)
	}
	if len(m.chiefAsks()) > 0 {
		sections = append(sections, pillSectionAsks)
	}
	if m.hasQueuePill() {
		sections = append(sections, pillSectionQueue)
	}
	return sections
}

// togglePillsExpanded toggles the pills panel expansion state.
func (m *UI) togglePillsExpanded() tea.Cmd {
	sections := m.pillSections()
	if len(sections) == 0 {
		return nil
	}
	m.pillsExpanded = !m.pillsExpanded
	if m.pillsExpanded {
		m.focusedPillSection = sections[0]
	}
	m.updateLayoutAndSize()

	// Make sure to follow scroll if follow is enabled when toggling pills.
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}

	return nil
}

// switchPillSection changes focus between the todo, ask and queue sections.
func (m *UI) switchPillSection(dir int) tea.Cmd {
	if !m.pillsExpanded {
		return nil
	}
	sections := m.pillSections()
	i := slices.Index(sections, m.effectiveFocusedSection())
	next := i + dir
	if i < 0 || next < 0 || next >= len(sections) {
		return nil
	}
	m.focusedPillSection = sections[next]
	m.updateLayoutAndSize()
	return nil
}

// effectiveFocusedSection returns the pill section that should be treated as
// focused for rendering. The stored focusedPillSection can go stale when its
// section loses all content (for example todos complete while the panel is open,
// or it defaults to todos before any todos exist). In that case we fall through
// to the first section that still has content so the expanded list stays
// populated.
func (m *UI) effectiveFocusedSection() pillSection {
	sections := m.pillSections()
	if len(sections) == 0 || slices.Contains(sections, m.focusedPillSection) {
		return m.focusedPillSection
	}
	return sections[0]
}

// pillsAreaHeight calculates the total height needed for the pills area.
func (m *UI) pillsAreaHeight() int {
	sections := m.pillSections()
	if len(sections) == 0 {
		return 0
	}

	pillsAreaHeight := pillHeightWithBorder
	if m.pillsExpanded {
		switch m.effectiveFocusedSection() {
		case pillSectionTodos:
			pillsAreaHeight += len(m.pillsSession().Todos)
		case pillSectionAsks:
			pillsAreaHeight += len(m.chiefAsks())
		case pillSectionQueue:
			pillsAreaHeight += m.promptQueue + len(m.queue.Parked(m.pillsSession().ID))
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
	asks := m.chiefAsks()
	parked := m.queue.Parked(m.pillsSession().ID)

	if !hasIncomplete && !hasQueue && len(asks) == 0 {
		return
	}

	effective := m.effectiveFocusedSection()
	todosFocused := m.pillsExpanded && effective == pillSectionTodos

	inProgressIcon := t.Tool.TodoInProgressIcon.Render(styles.SpinnerIcon)

	// The chief's todo list is the user's Today, which it keeps between
	// turns, so neither its pill nor its list spins while the chief works.
	todoName, todoSpinner := "To-Do", inProgressIcon
	if m.pillsAreChiefs() {
		todoName, todoSpinner = "Today", ""
	} else if m.todoIsSpinning {
		inProgressIcon = m.todoSpinner.View()
		todoSpinner = inProgressIcon
	}
	var pills []string
	if hasIncomplete {
		pills = append(pills, todoPill(m.pillsSession().Todos, todoName, todoSpinner, m.pillsExpanded, t))
	}
	if len(asks) > 0 {
		pills = append(pills, asksPill(asks, m.pillsExpanded, t))
	}
	if hasQueue {
		pills = append(pills, queuePill(m.promptQueue, m.queuePaused, len(parked), t))
	}

	var expandedList string
	if m.pillsExpanded {
		if todosFocused && hasIncomplete {
			expandedList = todoList(m.pillsSession().Todos, inProgressIcon, t, contentWidth)
		} else if effective == pillSectionAsks {
			expandedList = asksList(asks, t)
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
