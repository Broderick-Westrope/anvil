package model

import (
	"image"
	"image/color"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/notification"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// featureHost is what a feature may ask of UI. A method is added only when
// a second feature needs it, or when it is a UI-owned operation the
// existing methods can't express, and it documents its side effects. It
// never hands out *UI or its fields.
type featureHost interface {
	// SessionID is the root session's ID (UI's m.session), or "" when
	// there is none. It is not the drilled-in child on screen.
	SessionID() string
	// Dialogs is the dialog overlay.
	Dialogs() *dialog.Overlay
	// Relayout recomputes layout after the feature changed its panel.
	Relayout()
	// KeyMap is a copy of the current key bindings.
	KeyMap() KeyMap
	// InvalidateDiagrams re-renders every diagram item, in the root chat
	// and every drill-in, so an image that just arrived replaces its
	// placeholder. Each chat keeps its scroll position (Chat.
	// InvalidateDiagrams).
	InvalidateDiagrams()
	// AppBackground is the background Anvil paints the terminal with, or
	// nil when the TUI is transparent and the terminal's own shows.
	AppBackground() color.Color
	// PushDrillIn opens c as a drill-in labelled label, scrolled to its
	// top, focuses it and blurs the editor, as the tool and thinking
	// drill-ins do.
	PushDrillIn(c *Chat, label string)
	// ShowChatItem appends item to the root chat, never a drill-in on top
	// of it, and scrolls it into view when the chat follows its end. The
	// command arms the animation clock if item spins.
	ShowChatItem(item chat.MessageItem) tea.Cmd
	// RemoveChatItem removes the root chat's item with id, if it has one.
	RemoveChatItem(id string)
	// RootChatItem is the root chat's item with id, never a drill-in's, or
	// nil. The chat belongs to UI, so a feature that updates a root item in
	// place reads it here; reading has no side effects.
	RootChatItem(id string) chat.MessageItem
	// OpenQuitDialog opens the quit confirmation, or the pinned settle
	// variant, as the quit key does.
	OpenQuitDialog() tea.Cmd
	Quit() tea.Cmd
	// ViewedChildSessionID is the subagent session being viewed: the topmost
	// drill-in with a session, which a tool or thinking view on top still
	// belongs to. It's "" when the root chat is viewed.
	ViewedChildSessionID() string
	// DrilledChildSessionID is the root chat's child the drill-ins on
	// screen belong to: the bottom-most drill-in with a session, which a
	// subagent of it drilled into on top still belongs to. It's "" when
	// the root chat is viewed.
	DrilledChildSessionID() string
	// RestoreToComposer puts text back in the main editor, after any text
	// already there, so the human can send or edit it.
	RestoreToComposer(text string)
	// Notify returns the command that sends a desktop notification, or nil
	// when notifications are off or the window has focus.
	Notify(n notification.Notification) tea.Cmd
	// MainArea is the main chat area's rectangle as last laid out: left of
	// any sidebar, between the header (if any) and the editor. Dialogs are
	// drawn with the whole screen, so one that sits in the chat asks here.
	MainArea() image.Rectangle
	// ClearDrillIns closes every drill-in, back to the root chat, and
	// focuses it.
	ClearDrillIns()
	ToolItems(callID string) []chat.ToolMessageItem
	// ChatFocused reports whether the chat on screen, root or drill-in,
	// has keyboard focus rather than the editor or the sidebar.
	ChatFocused() bool
	// ToggleAllFolds opens or closes every turn in the chat on screen, root
	// or drill-in, as Chat.ToggleAllFolds, and reports whether they are now
	// open, and ok false when nothing there folds. It doesn't persist
	// anything.
	ToggleAllFolds() (open, ok bool)
}

// uiHost is UI as a featureHost.
type uiHost struct{ m *UI }

func (h uiHost) ToolItems(callID string) []chat.ToolMessageItem {
	return h.m.toolItemsByCallID(callID)
}

func (h uiHost) SessionID() string {
	if h.m.session == nil {
		return ""
	}
	return h.m.session.ID
}

func (h uiHost) Dialogs() *dialog.Overlay { return h.m.dialog }

func (h uiHost) Relayout() { h.m.updateLayoutAndSize() }

func (h uiHost) KeyMap() KeyMap { return h.m.keyMap }

func (h uiHost) InvalidateDiagrams() {
	if h.m.chat != nil {
		h.m.chat.InvalidateDiagrams()
	}
	for _, entry := range h.m.drillStack {
		if entry.chat != nil {
			entry.chat.InvalidateDiagrams()
		}
	}
}

func (h uiHost) AppBackground() color.Color {
	if h.m.isTransparent {
		return nil
	}
	return h.m.com.Styles.Background
}

func (h uiHost) PushDrillIn(c *Chat, label string) {
	c.SetFollow(false)
	c.Focus()
	h.m.drillStack = append(h.m.drillStack, drillInEntry{chat: c, label: label})
	h.m.textarea.Blur()
	h.m.focus = uiFocusMain
	h.m.updateLayoutAndSize()
	// Sizing a new chat pins it to the bottom; start at the top.
	c.ScrollToTop()
}

func (h uiHost) ShowChatItem(item chat.MessageItem) tea.Cmd {
	h.m.chat.AppendMessages(item)
	if h.m.chat.Follow() {
		h.m.chat.ScrollToBottom()
	}
	return h.m.ensureAnimating()
}

func (h uiHost) RemoveChatItem(id string) { h.m.chat.RemoveMessage(id) }

func (h uiHost) RootChatItem(id string) chat.MessageItem { return h.m.chat.MessageItem(id) }

func (h uiHost) OpenQuitDialog() tea.Cmd { return h.m.openQuitDialog() }

func (h uiHost) Quit() tea.Cmd { return h.m.quit() }

func (h uiHost) ViewedChildSessionID() string {
	entry, _ := h.m.viewedSessionEntry()
	return entry.sessionID
}

func (h uiHost) DrilledChildSessionID() string {
	for _, entry := range h.m.drillStack {
		if entry.sessionID != "" {
			return entry.sessionID
		}
	}
	return ""
}

func (h uiHost) Notify(n notification.Notification) tea.Cmd { return h.m.sendNotification(n) }
func (h uiHost) MainArea() image.Rectangle                  { return h.m.layout.main }

func (h uiHost) ClearDrillIns() {
	if !h.m.isDrilledIn() {
		return
	}
	h.m.clearDrillStack()
	h.m.chat.Focus()
	h.m.updateLayoutAndSize()
}

func (h uiHost) RestoreToComposer(text string) {
	if current := h.m.textarea.Value(); current != "" {
		text = current + "\n\n" + text
	}
	h.m.textarea.SetValue(text)
}

func (h uiHost) Reloading() bool { return h.m.reloading }

func (h uiHost) ChatFocused() bool { return h.m.focus == uiFocusMain }

func (h uiHost) ToggleAllFolds() (open, ok bool) { return h.m.activeChat().ToggleAllFolds() }

func (h uiHost) ComposerHasDraft() bool {
	return strings.TrimSpace(h.m.textarea.Value()) != "" || h.m.attachments.HasContent()
}

func (h uiHost) LoadComposer(input agent.QueuedInput) tea.Cmd {
	m := h.m
	m.setEditorText(input.Text)
	m.textarea.MoveToEnd()
	for _, a := range input.Attachments {
		m.attachments.Update(a)
	}
	chips, dropped := h.skillChips(input.Skills)
	for _, chip := range chips {
		m.attachments.Update(chip)
	}
	m.textarea.Focus()
	m.focus = uiFocusEditor
	return reportDroppedSkills(dropped)
}

func (h uiHost) TakeComposer() (agent.QueuedInput, bool) {
	m := h.m
	if m.focus != uiFocusEditor || m.isDrilledIn() || !h.ComposerHasDraft() {
		return agent.QueuedInput{}, false
	}
	input := agent.QueuedInput{
		Text:        strings.TrimSpace(m.textarea.Value()),
		Attachments: m.attachments.List(),
		Skills:      skillNames(m.attachments.SkillList()),
	}
	m.setEditorText("")
	m.attachments.Reset()
	return input, true
}

func (h uiHost) SubmitInput(input agent.QueuedInput) (tea.Cmd, bool) {
	chips, dropped := h.skillChips(input.Skills)
	cmd, consumed := h.m.submitInput(input, chips)
	return tea.Batch(cmd, reportDroppedSkills(dropped)), consumed
}

func (h uiHost) SubmitInputOr(input agent.QueuedInput, failed func(reason string) tea.Msg) (tea.Cmd, bool) {
	cmd, consumed := h.SubmitInput(input)
	return sendFailures(cmd, failed), consumed
}

// sendFailures is cmd with each error toast it delivers, directly, in a
// batch or as a tracked send's result, turned into failed(reason).
func sendFailures(cmd tea.Cmd, failed func(reason string) tea.Msg) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() tea.Msg {
		switch msg := cmd().(type) {
		case tea.BatchMsg:
			out := make(tea.BatchMsg, len(msg))
			for i, c := range msg {
				out[i] = sendFailures(c, failed)
			}
			return out
		case sendDoneMsg:
			if info, ok := msg.inner.(util.InfoMsg); ok && info.Type == util.InfoTypeError {
				msg.inner = failed(info.Msg)
			}
			return msg
		case util.InfoMsg:
			if msg.Type == util.InfoTypeError {
				return failed(msg.Msg)
			}
			return msg
		default:
			return msg
		}
	}
}

// skillChips turns skill names into chips, dropping, and returning the
// names of, skills that are no longer active.
func (h uiHost) skillChips(names []string) (chips []attachments.SkillAttachment, dropped []string) {
	for _, name := range names {
		skill := h.m.com.Workspace.ActiveSkillByName(name)
		if skill == nil {
			dropped = append(dropped, name)
			continue
		}
		chips = append(chips, attachments.SkillAttachment{Name: skill.Name, Instructions: skill.Instructions, Source: skill.Source})
	}
	return chips, dropped
}

func reportDroppedSkills(dropped []string) tea.Cmd {
	if len(dropped) == 0 {
		return nil
	}
	return util.ReportWarn("Dropped skills that are no longer active: " + strings.Join(dropped, ", "))
}
