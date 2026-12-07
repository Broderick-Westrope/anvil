package dialog

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	uv "github.com/charmbracelet/ultraviolet"
)

// SessionsID is the identifier for the session selector dialog.
const SessionsID = "session"

type sessionsMode uint8

// Possible modes a session item can be in.
const (
	sessionsModeNormal sessionsMode = iota
	sessionsModeDeleting
	sessionsModeUpdating
)

// Session is a session selector dialog.
type Session struct {
	// mouse gives the list wheel scrolling and click selection.
	mouse listMouse

	com                *common.Common
	help               help.Model
	list               *list.FilterableList
	input              textinput.Model
	selectedSessionInx int
	sessions           []session.Session
	showAll            bool
	// allSessions are every project's sessions, loaded the first time
	// the filter looks like a session ID; allLoading is set meanwhile.
	allSessions []session.Session
	allLoading  bool

	sessionsMode sessionsMode

	keyMap struct {
		Select        key.Binding
		Next          key.Binding
		Previous      key.Binding
		UpDown        key.Binding
		Delete        key.Binding
		Rename        key.Binding
		ConfirmRename key.Binding
		CancelRename  key.Binding
		ConfirmDelete key.Binding
		CancelDelete  key.Binding
		ToggleAll     key.Binding
		Close         key.Binding
	}
}

var _ Dialog = (*Session)(nil)

// NewSessions creates a new Session dialog.
func NewSessions(com *common.Common, selectedSessionID string) (*Session, error) {
	s := new(Session)
	s.sessionsMode = sessionsModeNormal
	s.com = com
	sessions, err := com.Workspace.ListSessions(context.TODO(), com.Workspace.WorkingDir())
	if err != nil {
		return nil, err
	}

	s.sessions = sessions
	sortPinnedFirst(s.sessions)
	for i, sess := range sessions {
		if sess.ID == selectedSessionID {
			s.selectedSessionInx = i
			break
		}
	}

	help := help.New()
	help.Styles = com.Styles.DialogHelpStyles()

	s.help = help
	s.list = list.NewFilterableList(sessionItems(com.Styles, sessionsModeNormal, sessions...)...)
	s.list.Focus()
	s.list.SetSelected(s.selectedSessionInx)

	s.input = textinput.New()
	s.input.SetVirtualCursor(false)
	s.input.Placeholder = "Enter session name"
	s.input.SetStyles(com.Styles.TextInput)
	s.input.Focus()

	s.keyMap.Select = key.NewBinding(
		key.WithKeys("enter", "tab", "ctrl+y"),
		key.WithHelp("enter", "choose"),
	)
	s.keyMap.Next = key.NewBinding(
		key.WithKeys("down", "ctrl+n"),
		key.WithHelp("↓", "next item"),
	)
	s.keyMap.Previous = key.NewBinding(
		key.WithKeys("up", "ctrl+p"),
		key.WithHelp("↑", "previous item"),
	)
	s.keyMap.UpDown = key.NewBinding(
		key.WithKeys("up", "down"),
		key.WithHelp("↑↓", "choose"),
	)
	s.keyMap.Delete = key.NewBinding(
		key.WithKeys("ctrl+x"),
		key.WithHelp("ctrl+x", "delete"),
	)
	s.keyMap.Rename = key.NewBinding(
		key.WithKeys("ctrl+r"),
		key.WithHelp("ctrl+r", "rename"),
	)
	s.keyMap.ConfirmRename = key.NewBinding(
		key.WithKeys("enter"),
		key.WithHelp("enter", "confirm"),
	)
	s.keyMap.CancelRename = key.NewBinding(
		key.WithKeys("esc"),
		key.WithHelp("esc", "cancel"),
	)
	s.keyMap.ConfirmDelete = key.NewBinding(
		key.WithKeys("y"),
		key.WithHelp("y", "delete"),
	)
	s.keyMap.CancelDelete = key.NewBinding(
		key.WithKeys("n", "esc"),
		key.WithHelp("n", "cancel"),
	)
	s.keyMap.Close = CloseKey
	s.keyMap.ToggleAll = key.NewBinding(
		key.WithKeys("ctrl+a"),
		key.WithHelp("ctrl+a", "all projects"),
	)

	return s, nil
}

// ID implements Dialog.
func (s *Session) ID() string {
	return SessionsID
}

// HandleMsg implements Dialog.
// isClickableRow reports whether clicks may select rows: not while a
// delete or rename prompt is open.
func (s *Session) isClickableRow(int) bool {
	return s.sessionsMode == sessionsModeNormal
}

func (s *Session) HandleMsg(msg tea.Msg) Action {
	if action, ok := s.mouse.handle(msg, s.list, s.isClickableRow, nil, func() Action { return s.HandleMsg(confirmKey) }); ok {
		return action
	}
	switch msg := msg.(type) {
	case allSessionsLoadedMsg:
		return s.allSessionsLoaded(msg)
	case tea.KeyPressMsg:
		switch s.sessionsMode {
		case sessionsModeDeleting:
			switch {
			case key.Matches(msg, s.keyMap.ConfirmDelete):
				action := s.confirmDeleteSession()
				s.setItems(sessionsModeNormal)
				s.list.ScrollToSelectedWithMargin(listScrollMargin)
				return action
			case key.Matches(msg, s.keyMap.CancelDelete):
				s.sessionsMode = sessionsModeNormal
				s.setItems(sessionsModeNormal)
			}
		case sessionsModeUpdating:
			switch {
			case key.Matches(msg, s.keyMap.ConfirmRename):
				action := s.confirmRenameSession()
				s.setItems(sessionsModeNormal)
				return action
			case key.Matches(msg, s.keyMap.CancelRename):
				s.sessionsMode = sessionsModeNormal
				s.setItems(sessionsModeNormal)
			default:
				item := s.list.SelectedItem()
				if item == nil {
					return nil
				}
				if sessionItem, ok := item.(*SessionItem); ok {
					return sessionItem.HandleInput(msg)
				}
			}
		default:
			switch {
			case key.Matches(msg, s.keyMap.Close):
				return ActionClose{}
			case key.Matches(msg, s.keyMap.ToggleAll):
				s.showAll = !s.showAll
				s.reloadSessions()
			case key.Matches(msg, s.keyMap.Rename):
				s.sessionsMode = sessionsModeUpdating
				s.setItems(sessionsModeUpdating)
			case key.Matches(msg, s.keyMap.Delete):
				if s.isCurrentSessionBusy() {
					return ActionCmd{util.ReportWarn("Agent is busy, please wait...")}
				}
				refusal := s.backgroundTasksRefusal()
				if refusal != nil {
					return refusal
				}
				s.sessionsMode = sessionsModeDeleting
				s.setItems(sessionsModeDeleting)
			case key.Matches(msg, s.keyMap.Previous):
				s.list.Focus()
				if s.list.IsSelectedFirst() {
					s.list.SelectLast()
				} else {
					s.list.SelectPrev()
				}
				s.list.ScrollToSelectedWithMargin(listScrollMargin)
			case key.Matches(msg, s.keyMap.Next):
				s.list.Focus()
				if s.list.IsSelectedLast() {
					s.list.SelectFirst()
				} else {
					s.list.SelectNext()
				}
				s.list.ScrollToSelectedWithMargin(listScrollMargin)
			case key.Matches(msg, s.keyMap.Select):
				if item := s.list.SelectedItem(); item != nil {
					sessionItem := item.(*SessionItem)
					return ActionSelectSession{sessionItem.Session}
				}
			default:
				prevValue := s.input.Value()
				var cmd tea.Cmd
				s.input, cmd = s.input.Update(msg)
				value := s.input.Value()
				if value != prevValue {
					s.list.SetFilter(value)
					s.setItems(sessionsModeNormal)
					s.list.ScrollToTop()
					s.list.SetSelected(0)
				}
				return ActionCmd{tea.Batch(cmd, s.loadAllSessions())}
			}
		}
	}
	return nil
}

// Cursor returns the cursor position relative to the dialog.
func (s *Session) Cursor() *tea.Cursor {
	return InputCursor(s.com.Styles, s.input.Cursor())
}

// Draw implements [Dialog].
func (s *Session) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := s.com.Styles
	width := max(0, min(defaultDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	height := max(0, min(defaultDialogHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()
	s.input.SetWidth(dialogInputTextWidth(t, s.input, innerWidth))
	listHeight, listTotalHeight, listWidth := sizeDialogList(t, s.list, innerWidth, height)

	// Hide the timestamps uniformly when the widest would crowd the title.
	applyInfoColumnVisibility(s.list.FilteredItems(), listWidth, sessionInfoMaxPercent)

	// This makes it so we do not scroll the list if we don't have to
	start, end := s.list.VisibleItemIndices()

	// if selected index is outside visible range, scroll to it
	if !s.mouse.scrolled && (s.selectedSessionInx < start || s.selectedSessionInx > end) {
		s.list.ScrollToSelectedWithMargin(listScrollMargin)
	}

	var cur *tea.Cursor
	rc := NewRenderContext(t, width)
	if s.showAll {
		rc.Title = "Sessions (all)"
	} else {
		rc.Title = "Sessions"
	}
	switch s.sessionsMode {
	case sessionsModeDeleting:
		rc.TitleStyle = t.Dialog.Sessions.DeletingTitle
		rc.TitleGradientFromColor = t.Dialog.Sessions.DeletingTitleGradientFromColor
		rc.TitleGradientToColor = t.Dialog.Sessions.DeletingTitleGradientToColor
		rc.ViewStyle = t.Dialog.Sessions.DeletingView
		deleteMsg := "Delete this session?"
		if item := s.selectedSessionItem(); item != nil && item.Pinned {
			deleteMsg = "This session is pinned. Delete anyway?"
		}
		rc.AddPart(t.Dialog.Sessions.DeletingMessage.Render(deleteMsg))
	case sessionsModeUpdating:
		rc.TitleStyle = t.Dialog.Sessions.RenamingingTitle
		rc.TitleGradientFromColor = t.Dialog.Sessions.RenamingTitleGradientFromColor
		rc.TitleGradientToColor = t.Dialog.Sessions.RenamingTitleGradientToColor
		rc.ViewStyle = t.Dialog.Sessions.RenamingView
		message := t.Dialog.Sessions.RenamingingMessage.Render("Rename this session?")
		rc.AddPart(message)
		item := s.selectedSessionItem()
		if item == nil {
			return nil
		}
		cur = item.Cursor()
		if cur == nil {
			break
		}

		start, end := s.list.VisibleItemIndices()
		selectedIndex := s.list.Selected()

		titleStyle := t.Dialog.Sessions.RenamingingTitle
		dialogStyle := t.Dialog.Sessions.RenamingView
		inputStyle := t.Dialog.InputPrompt

		// Adjust cursor position to account for dialog layout + message
		cur.X += inputStyle.GetBorderLeftSize() +
			inputStyle.GetMarginLeft() +
			inputStyle.GetPaddingLeft() +
			dialogStyle.GetBorderLeftSize() +
			dialogStyle.GetPaddingLeft() +
			dialogStyle.GetMarginLeft()
		cur.Y += titleStyle.GetVerticalFrameSize() +
			inputStyle.GetBorderTopSize() +
			inputStyle.GetMarginTop() +
			inputStyle.GetPaddingTop() +
			inputStyle.GetBorderBottomSize() +
			inputStyle.GetMarginBottom() +
			inputStyle.GetPaddingBottom() +
			dialogStyle.GetPaddingTop() +
			dialogStyle.GetBorderTopSize() +
			lipgloss.Height(message) - 1

		// move the cursor by one down until we see the selectedIndex
		for ; start <= end && start != selectedIndex && selectedIndex > -1; start++ {
			cur.Y += 1
		}
	default:
		inputView := t.Dialog.InputPrompt.Render(s.input.View())
		cur = s.Cursor()
		rc.AddPart(inputView)
	}
	listView := t.Dialog.List.Height(s.list.Height()).Render(s.list.Render())
	listView = joinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, s.list.Offset())
	rc.AddList(listView, t.Dialog.List, s.list.Width(), s.list.Height())
	rc.Help = renderDialogHelp(t, &s.help, s, innerWidth)

	view := rc.Render()
	s.mouse.setArea(rc.ListBounds, centerRect(area, view))

	DrawCenterCursor(scr, area, view, cur)
	return cur
}

func (s *Session) selectedSessionItem() *SessionItem {
	if item := s.list.SelectedItem(); item != nil {
		return item.(*SessionItem)
	}
	return nil
}

func (s *Session) confirmDeleteSession() Action {
	sessionItem := s.selectedSessionItem()
	s.sessionsMode = sessionsModeNormal
	if sessionItem == nil {
		return nil
	}
	refusal := s.backgroundTasksRefusal()
	if refusal != nil {
		return refusal
	}

	s.removeSession(sessionItem.ID())
	return ActionCmd{s.deleteSessionCmd(sessionItem.ID())}
}

func (s *Session) removeSession(id string) {
	isRemoved := func(sess session.Session) bool { return sess.ID == id }
	s.sessions = slices.DeleteFunc(slices.Clone(s.sessions), isRemoved)
	s.allSessions = slices.DeleteFunc(slices.Clone(s.allSessions), isRemoved)
}

func (s *Session) deleteSessionCmd(id string) tea.Cmd {
	return func() tea.Msg {
		err := s.com.Workspace.DeleteSession(context.TODO(), id)
		if err != nil {
			return util.NewErrorMsg(err)
		}
		return nil
	}
}

func (s *Session) confirmRenameSession() Action {
	sessionItem := s.selectedSessionItem()
	s.sessionsMode = sessionsModeNormal
	if sessionItem == nil {
		return nil
	}

	newTitle := strings.TrimSpace(sessionItem.InputValue())
	if newTitle == "" {
		return nil
	}
	session := sessionItem.Session
	session.Title = newTitle
	session.TitleIsCustom = true
	s.updateSession(session)
	return ActionCmd{s.updateSessionCmd(session)}
}

func (s *Session) updateSession(updated session.Session) {
	for _, sessions := range [][]session.Session{s.sessions, s.allSessions} {
		i := slices.IndexFunc(sessions, func(sess session.Session) bool { return sess.ID == updated.ID })
		if i >= 0 {
			sessions[i] = updated
		}
	}
}

func (s *Session) updateSessionCmd(session session.Session) tea.Cmd {
	return func() tea.Msg {
		_, err := s.com.Workspace.SaveSession(context.TODO(), session)
		if err != nil {
			return util.NewErrorMsg(err)
		}
		return nil
	}
}

func (s *Session) isCurrentSessionBusy() bool {
	sessionItem := s.selectedSessionItem()
	if sessionItem == nil {
		return false
	}

	if !s.com.Workspace.AgentIsReady() {
		return false
	}

	return s.com.Workspace.AgentIsSessionBusy(sessionItem.ID())
}

// backgroundTasksRefusal refuses to delete the selected session while
// background task calls run for it, which deleting it would orphan, or
// returns nil. Delete mode and its confirm both check, since a call can
// start in between.
func (s *Session) backgroundTasksRefusal() Action {
	sessionItem := s.selectedSessionItem()
	if sessionItem == nil || !s.com.Workspace.AgentIsReady() {
		return nil
	}
	var handles []string
	for _, task := range s.com.Workspace.AgentRunningBackgroundTasks(sessionItem.ID()) {
		handles = append(handles, task.Handle)
	}
	switch len(handles) {
	case 0:
		return nil
	case 1:
		return ActionCmd{util.ReportWarn(fmt.Sprintf("Subagent %s is still running in this session; wait for it or cancel it", handles[0]))}
	default:
		return ActionCmd{util.ReportWarn(fmt.Sprintf("Subagents %s are still running in this session; wait for them or cancel them", strings.Join(handles, ", ")))}
	}
}

// sortPinnedFirst stable-sorts sessions so pinned ones come first while
// preserving the existing recency order within each group.
func sortPinnedFirst(sessions []session.Session) {
	slices.SortStableFunc(sessions, func(a, b session.Session) int {
		switch {
		case a.Pinned == b.Pinned:
			return 0
		case a.Pinned:
			return -1
		default:
			return 1
		}
	})
}

// reloadSessions fetches sessions based on the showAll toggle and
// rebuilds the list.
func (s *Session) reloadSessions() {
	var workingDir string
	if !s.showAll {
		workingDir = s.com.Workspace.WorkingDir()
	}
	sessions, err := s.com.Workspace.ListSessions(context.TODO(), workingDir)
	if err != nil {
		return
	}
	s.sessions = sessions
	sortPinnedFirst(s.sessions)
	s.setItems(sessionsModeNormal)
	s.list.SelectFirst()
	s.list.ScrollToSelectedWithMargin(listScrollMargin)
}

// minSessionIDPrefix is the shortest filter matched against session IDs,
// so a short hex-looking word isn't taken for one.
const minSessionIDPrefix = 8

// looksLikeSessionID reports whether query could be a session ID or a
// prefix of one: at least minSessionIDPrefix characters of the UUID
// alphabet, in either case.
func looksLikeSessionID(query string) bool {
	if len(query) < minSessionIDPrefix {
		return false
	}
	for _, r := range strings.ToLower(query) {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && r != '-' {
			return false
		}
	}
	return true
}

// idMatches are the sessions whose ID starts with the filter, when it looks
// like a session ID: from every project once those have loaded, else from
// the sessions listed.
func (s *Session) idMatches() []session.Session {
	query := strings.ToLower(strings.TrimSpace(s.input.Value()))
	if !looksLikeSessionID(query) {
		return nil
	}
	source := s.sessions
	if s.allSessions != nil {
		source = s.allSessions
	}
	var matches []session.Session
	for _, sess := range source {
		if strings.HasPrefix(strings.ToLower(sess.ID), query) {
			matches = append(matches, sess)
		}
	}
	return matches
}

// setItems lists the sessions in mode: those whose ID the filter matches
// first, then the rest filtered by title.
func (s *Session) setItems(mode sessionsMode) {
	matches := s.idMatches()
	rest := slices.DeleteFunc(slices.Clone(s.sessions), func(sess session.Session) bool {
		return slices.ContainsFunc(matches, func(m session.Session) bool { return m.ID == sess.ID })
	})
	s.list.SetLeading(sessionItems(s.com.Styles, mode, matches...)...)
	s.list.SetItems(sessionItems(s.com.Styles, mode, rest...)...)
}

type allSessionsLoadedMsg struct {
	sessions []session.Session
	err      error
}

// loadAllSessions loads every project's sessions the first time the filter
// looks like a session ID, so an ID from another project still matches.
func (s *Session) loadAllSessions() tea.Cmd {
	if s.allSessions != nil || s.allLoading || !looksLikeSessionID(strings.TrimSpace(s.input.Value())) {
		return nil
	}
	s.allLoading = true
	return func() tea.Msg {
		sessions, err := s.com.Workspace.ListSessions(context.TODO(), "")
		return allSessionsLoadedMsg{sessions: sessions, err: err}
	}
}

func (s *Session) allSessionsLoaded(msg allSessionsLoadedMsg) Action {
	s.allLoading = false
	if msg.err != nil {
		return ActionCmd{util.ReportError(msg.err)}
	}
	s.allSessions = msg.sessions
	if s.allSessions == nil {
		s.allSessions = []session.Session{}
	}
	// A delete or rename prompt acts on the selected row, so it mustn't
	// move under it; the next rebuild picks the matches up.
	if s.sessionsMode != sessionsModeNormal {
		return nil
	}
	s.setItems(sessionsModeNormal)
	s.list.ScrollToTop()
	s.list.SetSelected(0)
	return nil
}

// ShortHelp implements [help.KeyMap].
func (s *Session) ShortHelp() []key.Binding {
	switch s.sessionsMode {
	case sessionsModeDeleting:
		return []key.Binding{
			s.keyMap.ConfirmDelete,
			s.keyMap.CancelDelete,
		}
	case sessionsModeUpdating:
		return []key.Binding{
			s.keyMap.ConfirmRename,
			s.keyMap.CancelRename,
		}
	default:
		return []key.Binding{
			s.keyMap.UpDown,
			s.keyMap.Rename,
			s.keyMap.Delete,
			s.keyMap.ToggleAll,
			s.keyMap.Select,
			s.keyMap.Close,
		}
	}
}

// FullHelp implements [help.KeyMap].
func (s *Session) FullHelp() [][]key.Binding {
	m := [][]key.Binding{}
	slice := []key.Binding{
		s.keyMap.UpDown,
		s.keyMap.Rename,
		s.keyMap.Delete,
		s.keyMap.ToggleAll,
		s.keyMap.Select,
		s.keyMap.Close,
	}

	switch s.sessionsMode {
	case sessionsModeDeleting:
		slice = []key.Binding{
			s.keyMap.ConfirmDelete,
			s.keyMap.CancelDelete,
		}
	case sessionsModeUpdating:
		slice = []key.Binding{
			s.keyMap.ConfirmRename,
			s.keyMap.CancelRename,
		}
	}
	for i := 0; i < len(slice); i += 4 {
		end := min(i+4, len(slice))
		m = append(m, slice[i:end])
	}
	return m
}
