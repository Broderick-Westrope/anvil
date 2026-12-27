package model

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"maps"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/fsext"
	"github.com/Broderick-Westrope/anvil/internal/herdr"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/recovery"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/stringext"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/autocomplete"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/completions"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	fimage "github.com/Broderick-Westrope/anvil/internal/ui/image"
	"github.com/Broderick-Westrope/anvil/internal/ui/logo"
	"github.com/Broderick-Westrope/anvil/internal/ui/notification"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/layout"
	"github.com/charmbracelet/ultraviolet/screen"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/editor"
	xstrings "github.com/charmbracelet/x/exp/strings"
)

// Compact mode breakpoints.
const (
	compactModeWidthBreakpoint  = 120
	compactModeHeightBreakpoint = 30
)

// If pasted text has more than 10 newlines, treat it as a file attachment.
const pasteLinesThreshold = 10

// If pasted text has more than 1000 columns, treat it as a file attachment.
const pasteColsThreshold = 1000

// Session details panel max height.
const sessionDetailsMaxHeight = 20

// TextareaMaxHeight is the maximum height of the prompt textarea.
const TextareaMaxHeight = 15

// editorHeightMargin is the vertical margin added to the textarea height to
// account for the attachments row (top) and bottom margin.
const editorHeightMargin = 2

// drillInChatTopMargin is the number of rows at the top of the main area
// consumed by the drill-in breadcrumb line plus its one-line margin. Draw,
// updateSize, and activeChatArea must all agree on this offset.
const drillInChatTopMargin = 2

// TextareaMinHeight is the minimum height of the prompt textarea.
const TextareaMinHeight = 3

// uiFocusState represents the current focus state of the UI.
type uiFocusState uint8

// Possible uiFocusState values.
const (
	uiFocusNone uiFocusState = iota
	uiFocusEditor
	uiFocusMain
	uiFocusSidebar
)

type uiState uint8

// Possible uiState values.
const (
	uiOnboarding uiState = iota
	uiLanding
	uiChat
)

// Slash autocomplete key bindings.
var (
	slashACUp    = key.NewBinding(key.WithKeys("up"))
	slashACDown  = key.NewBinding(key.WithKeys("down"))
	slashACEnter = key.NewBinding(key.WithKeys("enter"))
	slashACEsc   = key.NewBinding(key.WithKeys("esc", "alt+esc"))
	slashACTab   = key.NewBinding(key.WithKeys("tab"))
	slashACCtrlP = key.NewBinding(key.WithKeys("ctrl+p"))
)

type openEditorMsg struct {
	Text string
}

type (
	// cancelTimerExpiredMsg is sent when the cancel timer expires.
	cancelTimerExpiredMsg struct{}
	// userCommandsLoadedMsg is sent when user commands are loaded.
	userCommandsLoadedMsg struct {
		Commands []commands.CustomCommand
	}
	// skillsLoadedMsg carries the skills read at startup.
	skillsLoadedMsg struct {
		catalog workspace.SkillCatalog
	}
	// activeSkillsLoadedMsg carries the active skills read after a skills
	// event, which carries only the states.
	activeSkillsLoadedMsg struct {
		active []*skills.Skill
	}
	// mcpPromptsLoadedMsg is sent when mcp prompts are loaded.
	mcpPromptsLoadedMsg struct {
		Prompts []commands.MCPPrompt
	}
	// mcpStateChangedMsg is sent when there is a change in MCP client states.
	mcpStateChangedMsg struct {
		states map[string]mcp.ClientInfo
	}
	// sendMessageMsg is sent to send a message the user didn't type: an
	// MCP prompt, or /init's prompt, which is Untyped.
	sendMessageMsg struct {
		Content     string
		Attachments []message.Attachment
		Untyped     bool
	}

	// closeDialogMsg is sent to close the current dialog.
	closeDialogMsg struct{}
	// copyChatHighlightMsg is sent to copy the current chat highlight to clipboard.
	copyChatHighlightMsg struct{}

	// agentDrillInSessionLoadedMsg is sent when a drilled-in subagent
	// session's messages and metadata have been loaded asynchronously.
	agentDrillInSessionLoadedMsg struct {
		sessionID string
		messages  []message.Message
		session   *session.Session
	}

	// tickElapsedTimeMsg is sent once per second to refresh elapsed-time
	// displays for running subagent sessions.
	tickElapsedTimeMsg struct{}

	// checkAgentIdleMsg is sent as a polling message to wait for the agent
	// to finish cancelling before navigating to a new branch position.
	checkAgentIdleMsg struct {
		nav       dialog.ActionNavigateTree
		sessionID string // The session being cancelled.
		attempt   int
	}

	// triageNudgeMsg is sent once at startup when enough unresolved
	// permission decisions have piled up to recommend running
	// "anvil permissions triage".
	triageNudgeMsg struct {
		count int
	}
)

// UI represents the main user interface model.
type UI struct {
	recoveryHandler  func(recovery.Entry)
	recoveryEntry    recovery.Entry
	herdrHandler     func(herdr.State)
	herdrState       herdr.State
	herdrSent        bool
	herdrTickPending bool
	com              *common.Common
	session          *session.Session
	animClock        animClock

	// sessionLoad buffers message events for a session whose transcript is
	// being read off the event loop, so they can be replayed over the
	// snapshot once it lands.
	sessionLoad *pendingSessionLoad

	// composerSent is the composer state last reported to the workspace;
	// navigating is set while a branch navigation moves the leaf, and
	// composerClosed once the TUI exits.
	composerSent   composerSignal
	navigating     bool
	composerClosed bool

	// keeps track of read files while we don't have a session id
	sessionFileReads []string

	// initialSessionID is set when loading a specific session on startup.
	initialSessionID string
	// continueLastSession is set to continue the most recent session on startup.
	continueLastSession bool

	lastUserMessageTime int64

	// The width and height of the terminal in cells.
	width  int
	height int
	layout uiLayout

	isTransparent bool

	focus uiFocusState
	state uiState

	keyMap KeyMap
	keyenh tea.KeyboardEnhancementsMsg

	dialog *dialog.Overlay
	status *Status

	// isCanceling tracks whether the user has pressed escape once to cancel.
	isCanceling bool

	// pinSettled tracks whether the pinned-session quit settle prompt has
	// already been answered, so quit paths do not re-intercept.
	pinSettled bool

	// pinSettling tracks whether a quit-time pin settle write is in
	// flight. While true, quit requests are ignored so a plain quit
	// cannot race the write.
	pinSettling bool

	// triageNudgeShown tracks whether the startup permission-triage nudge
	// has already been surfaced, so it is shown at most once per process.
	triageNudgeShown bool

	header *header

	// sendProgressBar instructs the TUI to send progress bar updates to the
	// terminal.
	sendProgressBar    bool
	progressBarEnabled bool

	// caps hold different terminal capabilities that we query for.
	caps common.Capabilities

	// mouseEnabled is false when options.tui.mouse turns mouse capture off,
	// leaving selection, copy and scrolling to the terminal or tmux.
	mouseEnabled bool

	// Editor components
	textarea textarea.Model
	// textareaMouseSelecting is true while a mouse drag that started in the
	// textarea is selecting text.
	textareaMouseSelecting bool

	// Attachment list
	attachments *attachments.Attachments

	// promptModes and promptBadges cache the permission state shown in
	// the editor gutter, refreshed by refreshEditorPrompt.
	promptModes  promptModes
	promptBadges []promptBadge

	readyPlaceholder   string
	workingPlaceholder string

	// Completions state
	completions              *completions.Completions
	completionsOpen          bool
	completionsStartIndex    int
	completionsQuery         string
	completionsPositionStart image.Point // x,y where user typed '@'

	// Slash-command autocomplete state.
	slashAC              *autocomplete.Autocomplete
	slashACOpen          bool
	slashACStartIndex    int         // Position in textarea where '/' was typed.
	slashACPositionStart image.Point // Screen position where '/' was typed.

	// Chat components
	chat *Chat

	// drillStack holds entries for each level of drill-in navigation into
	// a subagent session, a tool's detail or an assistant's thinking.
	// m.chat and m.session always refer to the root session.
	drillStack []drillInEntry

	// elapsedTickRunning tracks whether the elapsed-time tick command is
	// currently scheduled so we avoid scheduling duplicate ticks.
	elapsedTickRunning bool

	// now returns the current time for time-based sidebar displays. Nil
	// means time.Now; tests inject a fixed clock.
	now func() time.Time

	// lsp
	lspStates map[string]workspace.LSPClientInfo

	// mcp
	mcpStates         map[string]mcp.ClientInfo
	mcpAuthFlows      map[string]*mcpAuthFlow
	nextMCPAuthFlowID uint64

	// skills
	skillStates   []*skills.SkillState
	builtinSkills []*skills.Skill
	// activeSkills are the active skills by name, read with the states so
	// Update never asks the workspace for one skill at a time.
	activeSkills map[string]*skills.Skill

	// sidebarLogo keeps a cached version of the sidebar sidebarLogo.
	sidebarLogo string

	// Sidebar scroll state for virtual scrolling.
	sidebarOffset           int  // current scroll offset in lines
	sidebarScrollable       bool // true when sidebar content exceeds available height
	sidebarScrollbarVisible bool
	sidebarScrollbarSeq     int    // sequence number for auto-hide timer
	sidebarMaxOffsetVal     int    // max scroll offset, computed in updateSidebarScrollState
	sidebarContent          string // cached rendered sidebar content
	sidebarTotalLines       int    // total lines in sidebarContent
	sidebarContentHeight    int    // available height for sidebar content
	sidebarContentWidth     int    // available width for sidebar content
	sidebarDrawLogo         string // logo to render (may differ from sidebarLogo for short heights)

	// Notification state
	notifyBackend       notification.Backend
	notifyWindowFocused bool
	// custom commands & mcp commands
	customCommands []commands.CustomCommand
	mcpPrompts     []commands.MCPPrompt

	// stashedDraft is the root session's unsent draft, put aside while a
	// drill-in hides the editor (draftStashed); draftRoot is the root
	// session it was written in.
	stashedDraft *composerDraft
	draftStashed bool
	draftRoot    string
	// features are the fork features routed to from the dispatchers.
	features features
	// queue is the queue controls feature: the queue dialog and parked
	// items.
	queue *queueControls
	// queuePaused is whether the pills session's queue is paused.
	queuePaused bool
	prompts     promptQueue

	// diagrams renders Mermaid diagrams in the chat, or is nil when
	// options.tui.diagrams is off.
	diagrams chat.DiagramRenderer
	// graphics draws diagrams and the images tools return. It exists
	// whether or not diagrams are on.
	graphics *graphicsFeature

	// forceCompactMode tracks whether compact mode is forced by user toggle
	forceCompactMode bool

	// isCompact tracks whether we're currently in compact layout mode (either
	// by user toggle or auto-switch based on window size)
	isCompact bool

	// detailsOpen tracks whether the details panel is open (in compact mode)
	detailsOpen bool

	// pills state
	pillsExpanded      bool
	focusedPillSection pillSection
	promptQueue        int
	pillsView          string

	// Todo spinner
	todoSpinner    spinner.Model
	todoIsSpinning bool

	// mouse highlighting related state
	lastClickTime time.Time

	// Prompt history for up/down navigation through previous messages.
	promptHistory historySnapshot

	// reloadHandoff is restored on Init, and reloadRequest is set once
	// the user confirms /reload-instance.
	reloadHandoff *reloadHandoff
	// handoffAck acks the restored handoff once handoffResends, its held
	// prompts' resends, have all been admitted or parked again.
	handoffAck     func()
	handoffResends int
	reloadRequest  *ReloadRequest
	// reloading freezes submissions and session changes while a reload
	// is being checked or confirmed; reloadExe is the binary it checked.
	reloading     bool
	reloadExe     string
	reloadBuildID string
	// reloadOps is nil outside tests.
	reloadOps *reloadOps
	// pendingSends counts tracked send commands that haven't returned,
	// so a reload never exits while a prompt is on its way to the agent.
	pendingSends int
	// hostEra changes at each host restart this window sees, so a refusal
	// that arrives after its restart ended is sent again at once.
	hostEra *hostEra

	// canvas is the reusable screen buffer. It is reallocated only when the
	// terminal dimensions change; screen.Clear resets every cell so stale
	// frames cannot leak between reuses.
	canvas                uv.ScreenBuffer
	pendingBranch         *branchReturnSnapshot
	branchReturn          *branchReturnSnapshot
	branchNavigation      *branchReturnSnapshot
	branchRestoreSnapshot *branchReturnSnapshot
	branchRestoring       bool
}

// drillInEntry represents one level of drill-in navigation. Subagent
// session entries have a sessionID; tool and thinking entries don't, and
// show part of the session beneath them.
type drillInEntry struct {
	sessionID string           // child session being viewed, if any
	chat      *Chat            // Chat instance for this level
	label     string           // breadcrumb label, e.g. "Explorer: Search auth"
	session   *session.Session // cached session for sidebar stats
	toolView  *ToolDetailView  // non-nil when this entry is a tool drill-in
}

// ToolDetailView tracks the source tool item for a tool drill-in.
type ToolDetailView struct {
	sourceItem chat.ToolMessageItem
}

// New creates a new instance of the [UI] model.
func New(com *common.Common, initialSessionID string, continueLast bool) *UI {
	// Editor components
	ta := newEditorTextarea(com.Styles)
	ta.Focus()

	ch := NewChat(com)

	keyMap := DefaultKeyMap()

	// Completions component
	comp := completions.New(
		com.Styles.Completions.Normal,
		com.Styles.Completions.Focused,
		com.Styles.Completions.Match,
	)

	todoSpinner := spinner.New(
		spinner.WithSpinner(spinner.MiniDot),
		spinner.WithStyle(com.Styles.Pills.TodoSpinner),
	)

	// Attachments component
	attachments := attachments.New(
		attachments.NewRenderer(com.Styles.Attachments),
		attachments.Keymap{
			DeleteMode: keyMap.Editor.AttachmentDeleteMode,
			DeleteAll:  keyMap.Editor.DeleteAllAttachments,
			Escape:     keyMap.Editor.Escape,
		},
	)

	header := newHeader(com)

	ui := &UI{
		com:                 com,
		dialog:              dialog.NewOverlay(),
		keyMap:              keyMap,
		textarea:            ta,
		chat:                ch,
		header:              header,
		completions:         comp,
		attachments:         attachments,
		todoSpinner:         todoSpinner,
		lspStates:           make(map[string]workspace.LSPClientInfo),
		mcpStates:           make(map[string]mcp.ClientInfo),
		mcpAuthFlows:        make(map[string]*mcpAuthFlow),
		notifyBackend:       notification.NoopBackend{},
		notifyWindowFocused: true,
		initialSessionID:    initialSessionID,
		continueLastSession: continueLast,
	}

	graphics := newGraphicsFeature(uiHost{ui}, &ui.caps, com)
	ui.features.register(graphics)
	ui.graphics = graphics
	if com.Workspace.DiagramsEnabled() {
		ui.diagrams = graphics
		ui.chat.SetDiagrams(graphics)
	}
	ui.features.register(newBranchSummaryFeature(uiHost{ui}, com, com.Workspace))
	ui.features.register(newFileOpenFeature(com.Workspace.WorkingDir))
	ui.features.register(newSubagentSteer(uiHost{ui}, com, com.Workspace))
	ui.queue = newQueueControls(uiHost{ui}, com, com.Workspace)
	ui.features.register(ui.queue)
	ui.features.register(newSubagentCalls())
	ui.features.register(newBackgroundTasksFeature(uiHost{ui}, com.Workspace))
	ui.features.register(newQuitJobs(uiHost{ui}, com, com.Workspace))
	ui.features.register(newSessionIDCopy(uiHost{ui}, com))
	ui.features.register(newFoldToggle(uiHost{ui}, com))
	ui.features.register(newAwayNotices(uiHost{ui}))
	ui.features.register(newRestartWaits(uiHost{ui}, com.Workspace))
	ui.features.register(newLeadsFeature(uiHost{ui}, com, com.Workspace))

	// Initialize slash-command autocomplete.
	ui.slashAC = autocomplete.New(nil, 10)
	ui.slashAC.SetStyles(autocomplete.Styles{
		Normal:         com.Styles.SlashAutocomplete.Normal,
		BuiltinName:    com.Styles.SlashAutocomplete.BuiltinName,
		CommandName:    com.Styles.SlashAutocomplete.CommandName,
		SkillName:      com.Styles.SlashAutocomplete.SkillName,
		BuiltinFocused: com.Styles.SlashAutocomplete.BuiltinFocused,
		CommandFocused: com.Styles.SlashAutocomplete.CommandFocused,
		SkillFocused:   com.Styles.SlashAutocomplete.SkillFocused,
		Description:    com.Styles.SlashAutocomplete.Description,
	})

	status := NewStatus(com, ui)

	ui.refreshEditorPrompt()
	ui.randomizePlaceholders()
	ui.textarea.Placeholder = ui.readyPlaceholder
	ui.status = status

	// Initialize compact mode from config
	ui.forceCompactMode = com.Config().Options.TUI.CompactMode

	desiredState := uiLanding
	desiredFocus := uiFocusEditor
	if !com.Config().IsConfigured() {
		desiredState = uiOnboarding
	}

	// set initial state
	ui.setState(desiredState, desiredFocus)

	opts := com.Config().Options

	// disable indeterminate progress bar
	ui.progressBarEnabled = opts.Progress == nil || *opts.Progress
	// enable transparent mode
	ui.isTransparent = opts.TUI.Transparent != nil && *opts.TUI.Transparent
	ui.mouseEnabled = mouseEnabledByConfig(opts)

	return ui
}

// Init initializes the UI model.
func (m *UI) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.state == uiOnboarding {
		if cmd := m.openModelsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	// load the user commands async
	cmds = append(cmds, m.loadCustomCommands())
	cmds = append(cmds, m.loadSkills)
	// load initial LSP state
	m.lspStates = m.com.Workspace.LSPGetStates()
	// Load initial MCP state. Like skills and LSPs, MCP clients that
	// connect during startup publish their state-changed events before
	// this model subscribes, so without a seed the sidebar and MCP
	// palette report no servers until the next state change.
	m.mcpStates = m.com.Workspace.MCPGetStates()
	// load initial session if specified. loadSessionMsg reloads prompt
	// history for the session that arrives, so history is only loaded here
	// when no session is coming; otherwise the no-session query would be
	// discarded and would hold the single connection the load waits on.
	if cmd := m.loadInitialSession(); cmd != nil {
		cmds = append(cmds, cmd)
	} else {
		cmds = append(cmds, m.loadPromptHistory())
	}
	// Check once whether to nudge the user to run permission triage.
	cmds = append(cmds, m.checkTriageNudge())
	if cmd := m.applyReloadHandoff(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

// loadInitialSession loads the initial session if one was specified on startup.
func (m *UI) loadInitialSession() tea.Cmd {
	switch {
	case m.state != uiLanding:
		// Only load if we're in landing state (i.e., fully configured)
		return nil
	case m.initialSessionID != "":
		return m.loadSession(m.initialSessionID)
	case m.continueLastSession:
		return func() tea.Msg {
			sessions, err := m.com.Workspace.ListSessions(context.Background(), m.com.Workspace.WorkingDir())
			if err != nil || len(sessions) == 0 {
				// No session to continue, so nothing will load history.
				return m.loadPromptHistory()()
			}
			return continueSessionMsg{sessionID: sessions[0].ID}
		}
	default:
		return nil
	}
}

// sendNotification returns a command that sends a notification if allowed by policy.
func (m *UI) sendNotification(n notification.Notification) tea.Cmd {
	if !m.shouldSendNotification() {
		return nil
	}

	backend := m.notifyBackend
	return func() tea.Msg {
		if err := backend.Send(n); err != nil {
			slog.Error("Failed to send notification", "error", err)
		}
		return nil
	}
}

// shouldSendNotification returns true if notifications should be sent based on
// current state. Focus reporting must be supported, window must not focused,
// and notifications must not be disabled in config.
func (m *UI) shouldSendNotification() bool {
	cfg := m.com.Config()
	if cfg != nil && cfg.Options != nil && cfg.Options.DisableNotifications {
		return false
	}
	return m.caps.ReportFocusEvents && !m.notifyWindowFocused
}

// setState changes the UI state and focus.
func (m *UI) setState(state uiState, focus uiFocusState) {
	if state == uiLanding {
		// Always turn off compact mode when going to landing
		m.isCompact = false
	}
	m.state = state
	m.focus = focus
	// Changing the state may change layout, so update it.
	m.updateLayoutAndSize()
}

// loadCustomCommands loads the custom commands asynchronously.
func (m *UI) loadCustomCommands() tea.Cmd {
	return func() tea.Msg {
		return commandsLoaded(loadCommands(m.com))
	}
}

// loadMCPrompts loads the MCP prompts asynchronously.
func (m *UI) loadMCPrompts() tea.Msg {
	return mcpPromptsLoadedMsg{Prompts: m.com.Workspace.MCPPromptCommands()}
}

// loadSkills reads the skills, which may take a call to the server.
func (m *UI) loadSkills() tea.Msg {
	return skillsLoadedMsg{catalog: m.com.Workspace.Skills()}
}

// loadActiveSkills reads the active skills, which may take a call to the
// server.
func (m *UI) loadActiveSkills() tea.Msg {
	return activeSkillsLoadedMsg{active: m.com.Workspace.Skills().Active}
}

func skillsByName(list []*skills.Skill) map[string]*skills.Skill {
	out := map[string]*skills.Skill{}
	for _, s := range list {
		out[s.Name] = s
	}
	return out
}

// activeChat returns the currently visible Chat — the top of the drill stack,
// or m.chat when no drill-in is active.
func (m *UI) activeChat() *Chat {
	if len(m.drillStack) > 0 {
		return m.drillStack[len(m.drillStack)-1].chat
	}
	return m.chat
}

// viewedSessionEntry returns the drill-stack entry of the subagent session
// being viewed: the topmost entry with a session ID. Thinking and tool
// drill-ins show part of the session beneath them, so they're skipped. It
// reports false when the viewed session is the root session.
func (m *UI) viewedSessionEntry() (drillInEntry, bool) {
	i := m.viewedSessionIndex()
	if i < 0 {
		return drillInEntry{}, false
	}
	return m.drillStack[i], true
}

// viewedSessionIndex returns the drill-stack index of viewedSessionEntry,
// or -1 when the viewed session is the root session.
func (m *UI) viewedSessionIndex() int {
	for i := len(m.drillStack) - 1; i >= 0; i-- {
		if m.drillStack[i].sessionID != "" {
			return i
		}
	}
	return -1
}

// viewedSession returns the session whose stats the header and sidebar
// show: the viewed subagent session once loaded, otherwise the root.
func (m *UI) viewedSession() *session.Session {
	// The zero entry returned for the root session has no session either.
	if entry, _ := m.viewedSessionEntry(); entry.session != nil {
		return entry.session
	}
	return m.session
}

// isDrilledIn returns true when any drill-in view is open on top of the
// root chat.
func (m *UI) isDrilledIn() bool {
	return len(m.drillStack) > 0
}

// topDrillIn is the chat of the drill-in on top, or nil.
func (m *UI) topDrillIn() *Chat {
	if len(m.drillStack) == 0 {
		return nil
	}
	return m.drillStack[len(m.drillStack)-1].chat
}

// clearDrillStack pops all drill-in entries and restores root state.
func (m *UI) clearDrillStack() {
	m.drillStack = nil
}

// findAgentToolItem returns the agent tool item of the task call that owns
// childSessionID (the call that made it, or the latest resume), in the
// root chat or any drill-in. A fork copies tool calls with their IDs, so
// the item must also come from the message that made the call.
func (m *UI) findAgentToolItem(childSessionID string) (chat.MessageItem, *Chat) {
	messageID, toolCallID, ok := m.com.Workspace.ParseAgentToolSessionID(m.features.calls.OwnerCall(childSessionID))
	if !ok {
		return nil, nil
	}
	chats := []*Chat{m.chat}
	for _, entry := range m.drillStack {
		chats = append(chats, entry.chat)
	}
	for _, c := range chats {
		item := c.MessageItem(toolCallID)
		if tool, ok := item.(chat.ToolMessageItem); ok && tool.MessageID() == messageID {
			return item, c
		}
	}
	return nil, nil
}

// findMessageItem searches the root chat and all drill-stack chats for
// an item matching the given ID. Returns nil if not found.
func (m *UI) findMessageItem(id string) chat.MessageItem {
	if item := m.chat.MessageItem(id); item != nil {
		return item
	}
	for _, entry := range m.drillStack {
		if item := entry.chat.MessageItem(id); item != nil {
			return item
		}
	}
	return nil
}

// findParentMessageItem searches the root chat and the drill-stack chats
// below the viewed subagent session for an item matching the given ID. The
// viewed session's parent agent item lives in one of those.
func (m *UI) findParentMessageItem(id string) chat.MessageItem {
	if item := m.chat.MessageItem(id); item != nil {
		return item
	}
	for i := m.viewedSessionIndex() - 1; i >= 0; i-- {
		if item := m.drillStack[i].chat.MessageItem(id); item != nil {
			return item
		}
	}
	return nil
}

// applyChatScroll scrolls the active chat by lines and, if the selection is
// then outside the viewport, moves it to the nearest visible edge. The
// selection is moved rather than scrolled to so a large coalesced delta is
// applied in full instead of being rewound to the selected item.
func (m *UI) applyChatScroll(lines int) {
	c := m.activeChat()
	c.ScrollBy(lines)
	if c.SelectedItemInView() {
		return
	}
	if lines > 0 && c.AtBottom() {
		c.SelectLast()
		return
	}
	c.SelectNearestInView(lines < 0)
}

// activeChatArea returns the rectangle the active chat is drawn into. When
// drilled into a subagent, the top of the main area is occupied by the
// breadcrumb line plus a one-line margin (see Draw), so the chat starts two
// rows lower. Mouse handling must translate coordinates against this same
// origin or clicks land one item off.
func (m *UI) activeChatArea() image.Rectangle {
	area := m.layout.main
	if m.isDrilledIn() {
		area.Min.Y = min(area.Min.Y+drillInChatTopMargin, area.Max.Y)
		area.Max.Y = max(area.Min.Y, area.Max.Y-m.features.drillInFooterLines())
	}
	return area
}

// Update handles updates to the UI model.
func (m *UI) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	observed := m.features.observe(msg)
	model, cmd := m.update(msg)
	m.trackHerdrState()
	drill := m.features.drillInTop(m.topDrillIn())
	return model, tea.Batch(observed, cmd, drill, m.ensureAnimating(), m.herdrTickCmd())
}

func (m *UI) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Registered first so it runs last, once the composer and draft have
	// settled.
	defer m.syncQueue()
	defer m.trackRecoverySession()
	defer m.syncComposerState()
	defer m.syncDraft()
	var cmds []tea.Cmd
	// Update terminal capabilities
	m.caps.Update(msg)
	switch msg := msg.(type) {
	case herdrTickMsg:
		m.herdrTickPending = false
	case tea.EnvMsg:
		// Is this Windows Terminal?
		if !m.sendProgressBar {
			m.sendProgressBar = slices.Contains(msg, "WT_SESSION")
		}
		cmds = append(cmds, common.QueryCmd(uv.Environ(msg)))
	case tea.ModeReportMsg:
		if m.caps.ReportFocusEvents {
			m.notifyBackend = notification.NewNativeBackend(notification.Icon)
		}
	case tea.FocusMsg:
		m.notifyWindowFocused = true
	case tea.BlurMsg:
		m.notifyWindowFocused = false
	case pubsub.Event[notify.Notification]:
		if cmd := m.handleAgentNotification(msg.Payload); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case loadSessionMsg:
		m.clearBranchState()
		m.clearDrillStack()
		if m.forceCompactMode {
			m.isCompact = true
		}
		m.setState(uiChat, m.focus)
		m.session = msg.session
		m.sidebarOffset = 0
		cmds = append(cmds, m.startLSPs(msg.lspFilePaths()))
		msgs := msg.messages
		m.setSessionMessages(msgs)
		// The snapshot was read off the event loop; replay what arrived for
		// this session since, or it would be lost under the snapshot. The
		// features saw each event before the snapshot replaced what they
		// knew, so they see it again.
		for _, event := range m.takeSessionLoadEvents(m.session.ID) {
			cmds = append(cmds, m.applySessionMessageEvent(event))
			cmds = append(cmds, m.features.observe(event))
		}
		if hasInProgressTodo(m.session.Todos) {
			// only start spinner if there is an in-progress todo
			if m.isRootBusy() {
				m.todoIsSpinning = true
				cmds = append(cmds, m.todoSpinner.Tick)
			}
			m.updateLayoutAndSize()
		}
		// Reload prompt history for the new session.
		m.historyReset()
		cmds = append(cmds, m.loadPromptHistory())
		m.updateLayoutAndSize()
		if cmd := m.startElapsedTickForJobs(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.startElapsedTickForTools(); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case sendMessageMsg:
		cmds = append(cmds, m.sendInput(msg.Content, msg.input()))
	case sendDoneMsg:
		cmds = append(cmds, m.handleSendDone(msg))
	case reloadPreflightMsg:
		cmds = append(cmds, m.handleReloadPreflight(msg))
	case hostReloadedMsg:
		cmds = append(cmds, m.handleHostReloaded(msg))
	case HostRebuiltMsg:
		cmds = append(cmds, m.handleHostRebuilt())
	case restartRefusedMsg:
		cmds = append(cmds, m.holdRefusedSend(msg))
	case HostRestartedMsg:
		cmds = append(cmds, m.resendHeld())
	case clientRebuiltMsg:
		cmds = append(cmds, m.handleClientRebuilt(msg))
	case reloadPausedMsg:
		cmds = append(cmds, m.handleReloadPaused(msg))
	case reloadHandoffWrittenMsg:
		cmds = append(cmds, m.handleReloadHandoffWritten(msg))

	case triageNudgeMsg:
		if !m.triageNudgeShown {
			m.triageNudgeShown = true
			cmds = append(cmds, util.ReportInfo(fmt.Sprintf(
				"Run \"anvil permissions triage\" to turn %d repeated approvals into rules", msg.count)))
		}

	case userCommandsLoadedMsg:
		m.customCommands = msg.Commands
		m.slashAC.SetItems(m.buildSlashACItems())
		dia := m.dialog.Dialog(dialog.CommandsID)
		if dia == nil {
			break
		}

		commands, ok := dia.(*dialog.Commands)
		if ok {
			commands.SetCustomCommands(m.customCommands)
		}

	case configReloadedMsg:
		cmds = append(cmds, m.handleConfigReloaded(msg))
	case mcpStateChangedMsg:
		m.mcpStates = msg.states
		if dia := m.dialog.Dialog(dialog.MCPPaletteID); dia != nil {
			if palette, ok := dia.(*dialog.MCPPalette); ok {
				for name, state := range msg.states {
					palette.SetEntryState(name, state.State, state.Counts)
					palette.SetEntryNeedsAuth(name, state.NeedsAuth)
				}
			}
		}
	case dialog.MCPAuthProgressMsg:
		// Drop messages from a superseded flow.
		if !m.isCurrentFlow(msg.ServerName, msg.FlowID) {
			break
		}
		// Forward to the dialog and re-issue the drain.
		if dia := m.dialog.Dialog(dialog.MCPAuthID); dia != nil {
			if d, ok := dia.(*dialog.MCPAuth); ok && d.ServerName() == msg.ServerName {
				d.HandleMsg(msg)
			}
		}
		cmds = append(cmds, m.drainMCPAuth(msg.ServerName))
	case dialog.MCPAuthDoneMsg:
		// Drop messages from a superseded flow.
		if !m.isCurrentFlow(msg.ServerName, msg.FlowID) {
			break
		}
		// Forward to the dialog (returns ActionClose; we close it
		// ourselves below rather than re-entering handleDialogMsg).
		if dia := m.dialog.Dialog(dialog.MCPAuthID); dia != nil {
			if d, ok := dia.(*dialog.MCPAuth); ok && d.ServerName() == msg.ServerName {
				d.HandleMsg(msg)
			}
		}
		m.dialog.CloseDialog(dialog.MCPAuthID)
		// Clean up the flow and refresh MCP state.
		delete(m.mcpAuthFlows, msg.ServerName)
		cmds = append(cmds, m.handleStateChanged())
	case dialog.MCPAuthErrMsg:
		// Drop messages from a superseded flow.
		if !m.isCurrentFlow(msg.ServerName, msg.FlowID) {
			break
		}
		if dia := m.dialog.Dialog(dialog.MCPAuthID); dia != nil {
			if d, ok := dia.(*dialog.MCPAuth); ok && d.ServerName() == msg.ServerName {
				d.HandleMsg(msg)
			}
		}
	case mcpPromptsLoadedMsg:
		m.mcpPrompts = msg.Prompts
		dia := m.dialog.Dialog(dialog.CommandsID)
		if dia == nil {
			break
		}

		commands, ok := dia.(*dialog.Commands)
		if ok {
			commands.SetMCPPrompts(m.mcpPrompts)
		}

	case promptHistoryLoadedMsg:
		// A load that finishes after the editor moved to another session
		// is for the wrong one.
		if msg.sessionID != m.historySessionID() {
			break
		}
		m.promptHistory.messages = nil
		for _, source := range msg.messages {
			state := composerFromMessage(source, m.com.Workspace.ActiveSkillByName, m.customCommands)
			if !state.isEmpty() {
				m.promptHistory.messages = append(m.promptHistory.messages, state)
			}
		}
		m.promptHistory.index = -1
		m.promptHistory.draft = composerSnapshot{}

	case closeDialogMsg:
		m.dialog.CloseFrontDialog()

	case pubsub.Event[session.Session]:
		if msg.Type == pubsub.DeletedEvent {
			if m.session != nil && m.session.ID == msg.Payload.ID {
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			break
		}

		// Update the cached session for any matching drill-stack entry so the
		// sidebar reflects live token/cost data for the viewed subagent.
		for i := range m.drillStack {
			if m.drillStack[i].sessionID == msg.Payload.ID {
				s := msg.Payload
				m.drillStack[i].session = &s
			}
		}

		// Update agent item token/cost stats for child sessions.
		if m.session != nil && msg.Payload.ID != m.session.ID {
			m.updateAgentItemSessionStats(msg.Payload)
		}

		if m.session != nil && msg.Payload.ID == m.session.ID {
			prevHasInProgress := hasInProgressTodo(m.session.Todos)
			prevPillsHeight := m.pillsAreaHeight()
			m.session = &msg.Payload
			if !prevHasInProgress && hasInProgressTodo(m.session.Todos) {
				m.todoIsSpinning = true
				cmds = append(cmds, m.todoSpinner.Tick)
			}
			// The pills panel reserves vertical space that the chat area
			// must yield. Recompute the layout whenever that footprint
			// changes (todos appearing, the list growing, etc.) so the
			// box renders on first paint rather than waiting for a toggle.
			// When the footprint is unchanged we still re-render the pill
			// content so status changes (e.g. the in-progress spinner)
			// show up.
			if m.pillsAreaHeight() != prevPillsHeight {
				m.updateLayoutAndSize()
			} else {
				m.renderPills()
			}
		}
	case continueSessionMsg:
		cmds = append(cmds, m.loadSession(msg.sessionID))
	case loadSessionFailedMsg:
		m.takeSessionLoadEvents(msg.sessionID)
		cmds = append(cmds, util.ReportError(msg.err))
		// A failed startup load leaves no session, and Init skipped history
		// expecting the load to bring it.
		if m.session == nil {
			cmds = append(cmds, m.loadPromptHistory())
		}
	case pubsub.Event[message.Message]:
		m.bufferSessionLoadEvent(msg)
		// Check if this is a child session message for an agent tool.
		if m.session == nil {
			break
		}

		// Update live stats on agent items for any child session message.
		// This runs regardless of whether we are drilled in.
		if msg.Payload.SessionID != m.session.ID {
			m.updateAgentItemStats(msg.Payload.SessionID, msg)
		}

		// Route to every drilled-in subagent Chat for this session, not just
		// the visible one: a thinking or tool drill-in on top of a subagent
		// reads from that subagent's items, so they must keep updating.
		// Fall through afterwards so handleChildSessionMessage still updates
		// the collapsed view on the root chat.
		for _, entry := range m.drillStack {
			if entry.sessionID != msg.Payload.SessionID {
				continue
			}
			switch msg.Type {
			case pubsub.CreatedEvent:
				cmds = append(cmds, m.appendSessionMessageToChat(entry.chat, msg.Payload))
			case pubsub.UpdatedEvent:
				cmds = append(cmds, m.updateSessionMessageToChat(entry.chat, msg.Payload))
			case pubsub.DeletedEvent:
				entry.chat.RemoveMessage(msg.Payload.ID)
			}
		}

		if msg.Payload.SessionID != m.session.ID {
			// This might be a child session message from an agent tool.
			if cmd := m.handleChildSessionMessage(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			if msg.Type != pubsub.DeletedEvent {
				if cmd := m.startElapsedTickForBackgroundResult(msg.Payload); cmd != nil {
					cmds = append(cmds, cmd)
				}
				if cmd := m.startElapsedTickForToolStart(msg.Payload); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			break
		}
		if cmd := m.applySessionMessageEvent(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
		// start the spinner if there is a new message
		if hasInProgressTodo(m.session.Todos) && m.isRootBusy() && !m.todoIsSpinning {
			m.todoIsSpinning = true
			cmds = append(cmds, m.todoSpinner.Tick)
		}
		// stop the spinner if the agent is not busy anymore
		if m.todoIsSpinning && !m.isRootBusy() {
			m.todoIsSpinning = false
		}
		// there is a number of things that could change the pills here so we want to re-render
		m.renderPills()
	case pubsub.Event[app.LSPEvent]:
		m.lspStates = m.com.Workspace.LSPGetStates()
	case pubsub.Event[workspace.CommandsChanged]:
		cmds = append(cmds, m.loadCustomCommands(), m.loadMCPrompts)
	case pubsub.Event[workspace.InstanceChanged]:
		// The views read config and the model as they render; the pills
		// are rendered ahead.
		m.renderPills()
	case skillsLoadedMsg:
		m.skillStates = msg.catalog.States
		m.builtinSkills = msg.catalog.Builtin
		m.activeSkills = skillsByName(msg.catalog.Active)
		m.slashAC.SetItems(m.buildSlashACItems())
	case activeSkillsLoadedMsg:
		m.activeSkills = skillsByName(msg.active)
		m.slashAC.SetItems(m.buildSlashACItems())
	case pubsub.Event[skills.Event]:
		// The states are the discovered ones; builtin skills are kept
		// apart in m.builtinSkills, so replacing them loses nothing.
		m.skillStates = msg.Payload.States
		m.slashAC.SetItems(m.buildSlashACItems())
		cmds = append(cmds, m.loadActiveSkills)
	case pubsub.Event[mcp.Event]:
		switch msg.Payload.Type {
		case mcp.EventStateChanged:
			return m, tea.Batch(
				m.handleStateChanged(),
				m.loadMCPrompts,
			)
		case mcp.EventPromptsListChanged:
			return m, handleMCPPromptsEvent(m.com.Workspace, msg.Payload.Name)
		case mcp.EventToolsListChanged:
			return m, handleMCPToolsEvent(m.com.Workspace, msg.Payload.Name)
		case mcp.EventResourcesListChanged:
			return m, handleMCPResourcesEvent(m.com.Workspace, msg.Payload.Name)
		case mcp.EventNeedsAuth:
			return m, util.ReportWarn(fmt.Sprintf(
				"%s needs re-authentication — open the MCP palette "+
					"(ctrl+p → MCP Servers) and press enter",
				msg.Payload.Name))
		}
	case pubsub.Event[permission.PermissionRequest]:
		// An update carries the reviewer's opinion for a prompt that is
		// already open; it must not reopen the dialog or notify again.
		if msg.Type == pubsub.UpdatedEvent {
			if d, ok := m.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions); ok {
				d.SetReview(msg.Payload.ID, msg.Payload.Review)
			}
			m.prompts.update(msg.Payload)
			break
		}
		if msg.Type == pubsub.DeletedEvent {
			m.endPrompt(msg.Payload.ID)
			break
		}
		m.showPrompt(msg.Payload)
		if cmd := m.sendNotification(notification.Notification{
			Title:   "Anvil is waiting...",
			Message: fmt.Sprintf("Permission required to execute \"%s\"", msg.Payload.ToolName),
		}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case pubsub.Event[permission.PermissionNotification]:
		m.handlePermissionNotification(msg.Payload)
		// An automatic approval moves a call back to running without a new
		// start time, so nothing else restarts a tick that stopped while
		// it awaited permission.
		if cmd := m.startElapsedTickForTools(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case cancelTimerExpiredMsg:
		m.isCanceling = false
	case tea.TerminalVersionMsg:
		termVersion := strings.ToLower(msg.Name)
		// Only enable progress bar for the following terminals.
		if !m.sendProgressBar {
			m.sendProgressBar = xstrings.ContainsAnyOf(termVersion, "ghostty", "iterm2", "rio")
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		// Suppress the chat's full-height scan during the resize so a drag
		// only reflows visible items; it settles (and recomputes) shortly
		// after the last resize event.
		if m.state == uiChat {
			// Use the active (possibly drilled-in) chat, not the root.
			cmds = append(cmds, m.activeChat().BeginResize())
		}
		m.updateLayoutAndSize()
		if m.state == uiChat && m.activeChat().Follow() {
			m.activeChat().ScrollToBottom()
		}
	case tea.KeyboardEnhancementsMsg:
		m.keyenh = msg
		if msg.SupportsKeyDisambiguation() {
			m.keyMap.Models.SetHelp("ctrl+m", "models")
			m.keyMap.Editor.Newline.SetHelp("shift+enter", "newline")
		}
	case copyChatHighlightMsg:
		cmds = append(cmds, m.copyChatHighlight())
	case DelayedClickMsg:
		// Handle delayed single-click action (e.g., expansion or drill-in).
		if _, cmd := m.activeChat().HandleDelayedClick(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tea.MouseClickMsg:
		// Pass mouse events to dialogs first if any are open. A click
		// or wheel can produce an action (a double click confirms), so
		// route it like a key press.
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		if cmd := m.handleClickFocus(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

		// Check if the click landed on an attachment's remove button.
		// The attachment chips are rendered on the first row of the
		// editor layout area, above the textarea.
		if msg.Button == uv.MouseLeft && len(m.attachments.List()) > 0 && msg.Y == m.layout.editor.Min.Y {
			relX := msg.X - m.layout.editor.Min.X
			if m.attachments.HandleClick(relX) {
				return m, tea.Batch(cmds...)
			}
		}

		if m.handleTextareaMouse(msg) {
			return m, tea.Batch(cmds...)
		}

		switch m.state {
		case uiChat:
			chatArea := m.activeChatArea()
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= chatArea.Min.X
			y -= chatArea.Min.Y
			if !image.Pt(msg.X, msg.Y).In(m.layout.sidebar) {
				if handled, cmd := m.activeChat().HandleMouseDown(x, y); handled {
					m.lastClickTime = time.Now()
					if cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
			}
		}

	case tea.MouseMotionMsg:
		// Pass mouse events to dialogs first if any are open. A click
		// or wheel can produce an action (a double click confirms), so
		// route it like a key press.
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		// A drag that started in the textarea selects there and must not
		// edge-scroll or highlight the chat.
		if m.handleTextareaMouse(msg) {
			return m, tea.Batch(cmds...)
		}

		switch m.state {
		case uiChat:
			if msg.Y <= 0 {
				m.activeChat().ScrollBy(-1)
				if !m.activeChat().SelectedItemInView() {
					m.activeChat().SelectPrev()
					m.activeChat().ScrollToSelected()
				}
			} else if msg.Y >= m.activeChat().Height()-1 {
				m.activeChat().ScrollBy(1)
				if !m.activeChat().SelectedItemInView() {
					m.activeChat().SelectNext()
					m.activeChat().ScrollToSelected()
				}
			}

			chatArea := m.activeChatArea()
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= chatArea.Min.X
			y -= chatArea.Min.Y
			m.activeChat().HandleMouseDrag(x, y)
		}

	case tea.MouseReleaseMsg:
		// Pass mouse events to dialogs first if any are open. A click
		// or wheel can produce an action (a double click confirms), so
		// route it like a key press.
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		if m.handleTextareaMouse(msg) {
			return m, tea.Batch(cmds...)
		}

		switch m.state {
		case uiChat:
			chatArea := m.activeChatArea()
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= chatArea.Min.X
			y -= chatArea.Min.Y
			if m.activeChat().HandleMouseUp(x, y) && m.activeChat().HasHighlight() {
				cmds = append(cmds, tea.Tick(doubleClickThreshold, func(t time.Time) tea.Msg {
					if time.Since(m.lastClickTime) >= doubleClickThreshold {
						return copyChatHighlightMsg{}
					}
					return nil
				}))
			}
		}
	case common.CoalescedWheelMsg:
		// Pass mouse events to dialogs first if any are open. A click
		// or wheel can produce an action (a double click confirms), so
		// route it like a key press.
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		// Otherwise handle mouse wheel for chat. Use the coalesced delta
		// directly as the line count. Terminals like Ghostty send DeltaY=3
		// per physical wheel tick (matching their native scrollback), while
		// others send DeltaY=1.
		switch m.state {
		case uiChat:
			// When sidebar is focused, route wheel events to sidebar scrolling.
			if m.focus == uiFocusSidebar {
				lines := int(msg.DeltaY)
				if lines != 0 {
					m.sidebarOffset = max(0, min(m.sidebarOffset+lines, m.sidebarMaxOffsetVal))
					m.sidebarScrollbarSeq++
					m.sidebarScrollbarVisible = true
					cmds = append(cmds, sidebarScrollbarHideCmd(m.sidebarScrollbarSeq))
				}
				break
			}
			lines := int(msg.DeltaY)
			if lines == 0 {
				break
			}
			m.applyChatScroll(lines)
		}
	case animTickMsg:
		if cmd := m.handleAnimTick(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case chatWarmMsg:
		// A resize has settled; warm the message cache one batch at a
		// time so height recomputes never block the UI thread. Step the
		// chat that started warming (carried in the message), not
		// activeChat(): drilling in or out mid-warm must not strand the
		// original chat with a cold cache.
		cmd, done := msg.chat.WarmStep(msg.seq)
		if cmd != nil {
			cmds = append(cmds, cmd)
		} else if done && m.state == uiChat && msg.chat == m.activeChat() {
			// Heights are cached now, so the final layout pass is cheap.
			m.updateLayoutAndSize()
		}
	case sidebarScrollbarHideMsg:
		if msg.seq == m.sidebarScrollbarSeq && m.focus != uiFocusSidebar {
			m.sidebarScrollbarVisible = false
		}
	case spinner.TickMsg:
		if m.dialog.HasDialogs() {
			// route to dialog
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if m.state == uiChat && m.hasSession() && hasInProgressTodo(m.session.Todos) && m.todoIsSpinning {
			var cmd tea.Cmd
			m.todoSpinner, cmd = m.todoSpinner.Update(msg)
			if cmd != nil {
				m.renderPills()
				cmds = append(cmds, cmd)
			}
		}

	case tea.KeyPressMsg:
		if cmd := m.handleKeyPressMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tea.PasteMsg:
		if cmd := m.handlePasteMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case openEditorMsg:
		m.closeSlashAC(true)
		prevHeight := m.textarea.Height()
		m.textarea.SetValue(msg.Text)
		m.textarea.MoveToEnd()
		cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
	case checkAgentIdleMsg:
		if cmd := m.handleCheckAgentIdle(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case navigateTreeDoneMsg:
		if cmd := m.handleNavigateTreeDone(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tickElapsedTimeMsg:
		// invalidateRunningAgentCaches performs a single pass per chat that
		// both invalidates caches and reports whether any agent is still
		// running — eliminating a separate hasRunningSubagents scan.
		anyRunning := m.invalidateRunningAgentCaches()
		anyTimed := m.syncToolTimers()
		shouldContinue := anyRunning || anyTimed || (m.isDrilledIn() && m.isViewedSubagentRunning()) || m.hasRunningJobs()
		if shouldContinue {
			cmds = append(cmds, tickElapsedTime())
		} else {
			m.elapsedTickRunning = false
		}
	case pinSettleFailedMsg:
		// A failed settle write must not quit silently: clear the settled
		// and settling flags so the user regains control and the next
		// quit attempt re-prompts, and surface the error so the user
		// never believes an unpin or note change succeeded.
		m.pinSettled = false
		m.pinSettling = false
		cmds = append(cmds, util.ReportError(msg.err))
	case util.InfoMsg:
		if msg.Type == util.InfoTypeError {
			slog.Error("Error reported", "error", msg.Msg)
		}
		m.status.SetInfoMsg(msg)
		ttl := msg.TTL
		if ttl <= 0 {
			ttl = DefaultStatusTTL
		}
		cmds = append(cmds, clearInfoMsgCmd(ttl, msg))
	case app.UpdateAvailableMsg:
		text := fmt.Sprintf("Anvil update available: v%s → v%s.", msg.CurrentVersion, msg.LatestVersion)
		if msg.IsDevelopment {
			text = fmt.Sprintf("This is a development version of Anvil. The latest version is v%s.", msg.LatestVersion)
		}
		// As a message, so features see it replace what's shown.
		cmds = append(cmds, util.CmdHandler(util.InfoMsg{
			Type: util.InfoTypeUpdate,
			Msg:  text,
			TTL:  10 * time.Second,
		}))
	case util.ClearStatusMsg:
		m.status.ClearInfoMsg(msg.Of)
	case completions.CompletionItemsLoadedMsg:
		if m.completionsOpen {
			m.completions.SetItems(msg.Files, msg.Resources)
		}
	case uv.KittyGraphicsEvent:
		if !bytes.HasPrefix(msg.Payload, []byte("OK")) {
			slog.Warn("Unexpected Kitty graphics response",
				"response", string(msg.Payload),
				"options", msg.Options)
		}
	case util.AgentDrillInMsg:
		if msg.SessionID == "" {
			break
		}
		newChat := NewChat(m.com)
		newChat.SetFollow(true)
		newChat.Focus()
		m.drillStack = append(m.drillStack, drillInEntry{
			sessionID: msg.SessionID,
			chat:      newChat,
			label:     msg.Label,
		})
		// Disable the editor while viewing a subagent.
		m.textarea.Blur()
		m.focus = uiFocusMain
		// Recalculate layout so editor height becomes 0 and main area
		// expands. This also correctly sizes the new chat.
		m.updateLayoutAndSize()
		cmds = append(cmds, m.loadAgentDrillInSession(msg.SessionID))
		// Start the elapsed tick if the viewed subagent is running.
		if !m.elapsedTickRunning && m.isViewedSubagentRunning() {
			m.elapsedTickRunning = true
			cmds = append(cmds, tickElapsedTime())
		}

	case util.ToolDrillInMsg:
		toolItem, ok := msg.ToolItem.(chat.ToolMessageItem)
		if !ok {
			break
		}
		newChat := NewChat(m.com)
		detailItems := chat.BuildToolDetailItems(m.com.Styles, toolItem, m.graphics.For(newChat))
		// Follow when the tool is still running so streaming output
		// auto-scrolls; otherwise start at the top.
		newChat.SetFollow(toolItem.Status() == chat.ToolStatusRunning)
		newChat.Focus()
		newChat.SetMessages(detailItems...)
		newChat.ScrollToBottomAndSelectLast()
		m.drillStack = append(m.drillStack, drillInEntry{
			chat:     newChat,
			label:    msg.Label,
			toolView: &ToolDetailView{sourceItem: toolItem},
		})
		// Disable the editor while viewing a tool detail.
		m.textarea.Blur()
		m.focus = uiFocusMain
		// Recalculate layout so editor height becomes 0 and main area
		// expands. This also correctly sizes the new chat.
		m.updateLayoutAndSize()

	case util.ThinkingDrillInMsg:
		source, ok := msg.Source.(*chat.AssistantMessageItem)
		if !ok {
			break
		}
		detail := chat.NewThinkingDetailItem(m.com.Styles, source)
		newChat := NewChat(m.com)
		// Follow while the thinking still streams; otherwise start at the
		// top.
		follow := !detail.Finished()
		newChat.SetFollow(follow)
		newChat.Focus()
		newChat.SetMessages(detail)
		newChat.SelectLast()
		m.drillStack = append(m.drillStack, drillInEntry{
			chat:  newChat,
			label: "Thinking",
		})
		m.textarea.Blur()
		m.focus = uiFocusMain
		m.updateLayoutAndSize()
		// Sizing a new chat pins it to the bottom, so scroll to the top
		// afterwards.
		if !follow {
			newChat.ScrollToTop()
		}

	case agentDrillInSessionLoadedMsg:
		// Find the matching entry and populate it.
		for i := range m.drillStack {
			if m.drillStack[i].sessionID != msg.sessionID {
				continue
			}
			m.drillStack[i].session = msg.session

			// Convert messages to chat items using the shared helper, then
			// prefer the live items: they have had every event since the
			// drill-in, so they're never older than the snapshot.
			items := mergeLiveItems(m.messagesToChatItems(msg.messages), m.drillStack[i].chat)
			m.drillStack[i].chat.SetMessages(items...)

			// Map nested tool IDs to their containers.
			for _, item := range items {
				if _, ok := item.(chat.NestedToolContainer); ok {
					if tmi, ok := item.(chat.ToolMessageItem); ok {
						m.drillStack[i].chat.UpdateNestedToolIDs(tmi.ToolCall().ID)
					}
				}
			}

			if m.drillStack[i].chat.Follow() {
				m.drillStack[i].chat.ScrollToBottom()
			}
			m.drillStack[i].chat.SelectLast()
			break
		}

	default:
		if cmd, ok := m.features.handleMsg(msg); ok {
			cmds = append(cmds, cmd)
			break
		}
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}

	// A thinking drill-in renders an item that lives in another chat, so
	// message updates never scroll it. Keep whichever drill-in is visible
	// pinned to the bottom after each message event while it follows; for
	// agent drill-ins this repeats a scroll their own updates already did.
	if _, ok := msg.(pubsub.Event[message.Message]); ok && m.isDrilledIn() && m.activeChat().Follow() {
		m.activeChat().ScrollToBottom()
	}

	// This logic gets triggered on any message type, but should it?
	switch m.focus {
	case uiFocusMain:
	case uiFocusEditor:
		// Textarea placeholder logic
		if m.isTargetBusy() {
			m.textarea.Placeholder = m.workingPlaceholder
		} else {
			m.textarea.Placeholder = m.readyPlaceholder
		}
		if p := m.promptModes.modePlaceholder(); p != "" {
			m.textarea.Placeholder = p
		}
	}

	// at this point this can only handle [message.Attachment] message, and we
	// should return all cmds anyway.
	_ = m.attachments.Update(msg)
	return m, tea.Batch(cmds...)
}

func (m *UI) SetRecoveryHandler(handler func(recovery.Entry)) {
	m.recoveryHandler = handler
}

// SessionID returns the ID of the active session, or an empty string when
// no session has been started.
func (m *UI) SessionID() string {
	if !m.hasSession() {
		return ""
	}
	return m.session.ID
}

// SessionTitle returns the title of the active session, or an empty string
// when there is none.
func (m *UI) SessionTitle() string {
	if !m.hasSession() {
		return ""
	}
	return m.session.Title
}

func (m *UI) trackRecoverySession() {
	if m.recoveryHandler == nil {
		return
	}
	var entry recovery.Entry
	if m.hasSession() {
		entry.SessionID = m.session.ID
		entry.Title = m.session.Title
		entry.WorkingDir = m.com.Workspace.WorkingDir()
	}
	if entry != m.recoveryEntry {
		m.recoveryEntry = entry
		m.recoveryHandler(entry)
	}
}

// expandedToolPatterns returns the expanded_tools glob patterns from
// config, or nil when the config is unavailable.
// toolItemOptions returns the options used to build tool message items.
func (m *UI) toolItemOptions() chat.ToolItemOptions {
	return chat.ToolItemOptions{
		ExpandedPatterns: m.expandedToolPatterns(),
		WorkingDir:       m.com.Workspace.WorkingDir(),
		ChiefSessionID:   m.com.Workspace.ChiefSessionID(),
	}
}

func (m *UI) expandedToolPatterns() []string {
	cfg := m.com.Config()
	if cfg == nil || cfg.Options == nil {
		return nil
	}
	return cfg.Options.ExpandedTools
}

// setSessionMessages sets the messages for the current session in the chat.
func (m *UI) setSessionMessages(msgs []message.Message) {
	// Build tool result map to link tool calls with their results
	msgPtrs := make([]*message.Message, len(msgs))
	for i := range msgs {
		msgPtrs[i] = &msgs[i]
	}
	toolResultMap := chat.BuildToolResultMap(msgPtrs)
	if len(msgPtrs) > 0 {
		m.lastUserMessageTime = msgPtrs[0].CreatedAt
	}

	// Add messages to chat with linked tool results
	items := make([]chat.MessageItem, 0, len(msgs)*2)
	for _, msg := range msgPtrs {
		switch msg.Role {
		case message.User:
			m.lastUserMessageTime = msg.CreatedAt
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.toolItemOptions(), m.diagrams)...)
		case message.Assistant:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.toolItemOptions(), m.diagrams)...)
			if chat.HasInfoFooter(msg) {
				infoItem := chat.NewAssistantInfoItem(m.com.Styles, msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
				items = append(items, infoItem)
			}
		default:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.toolItemOptions(), m.diagrams)...)
		}
	}

	// Load nested tool calls for agent/agentic_fetch tools.
	m.loadNestedToolCalls(items)

	m.chat.SetMessages(items...)
	// A session killed mid-generation can persist an assistant message with
	// no Finish part, which still reports spinning even though nothing is
	// running. Unless the agent is busy, freeze what is spinning now so the
	// reload does not show a ghost "working" spinner (and a second one
	// alongside any tool spinner). Events for those messages unfreeze them.
	if !m.isRootBusy() {
		m.chat.FreezeSpinners()
	}
	m.chat.ScrollToBottomAndSelectLast()
}

// loadNestedToolCalls recursively loads nested tool calls for agent/agentic_fetch tools.
func (m *UI) loadNestedToolCalls(items []chat.MessageItem) {
	for _, item := range items {
		nestedContainer, ok := item.(chat.NestedToolContainer)
		if !ok {
			continue
		}
		toolItem, ok := item.(chat.ToolMessageItem)
		if !ok {
			continue
		}

		tc := toolItem.ToolCall()
		messageID := toolItem.MessageID()

		// Get the agent tool session ID: the call's own, or for a resume,
		// the child session it continued.
		callID := m.com.Workspace.CreateAgentToolSessionID(messageID, tc.ID)
		agentSessionID := callID
		call, err := m.com.Workspace.GetSubagentCall(context.Background(), callID)
		linked := err == nil
		if linked {
			agentSessionID = call.SessionID
		} else if !errors.Is(err, sql.ErrNoRows) {
			slog.Warn("Failed to load task call link", "call", callID, "error", err)
		}

		// Fetch nested messages, keeping only those this call produced.
		nestedMsgs, err := m.com.Workspace.ListMessages(context.Background(), agentSessionID)
		if err != nil || len(nestedMsgs) == 0 {
			continue
		}
		ownsChild := linked && latestResumeCall(nestedMsgs) == callID
		nestedMsgs = messagesOfCall(nestedMsgs, agentSessionID, callID)

		// Build tool result map for nested messages.
		nestedMsgPtrs := make([]*message.Message, len(nestedMsgs))
		for i := range nestedMsgs {
			nestedMsgPtrs[i] = &nestedMsgs[i]
		}
		nestedToolResultMap := chat.BuildToolResultMap(nestedMsgPtrs)

		// Extract nested tool items.
		var nestedTools []chat.ToolMessageItem
		for _, nestedMsg := range nestedMsgPtrs {
			nestedItems := chat.ExtractMessageItems(m.com.Styles, nestedMsg, nestedToolResultMap, m.toolItemOptions(), nil)
			for _, nestedItem := range nestedItems {
				if nestedToolItem, ok := nestedItem.(chat.ToolMessageItem); ok {
					// Mark nested tools as simple (compact) rendering.
					if simplifiable, ok := nestedToolItem.(chat.Compactable); ok {
						simplifiable.SetCompact(true)
					}
					nestedTools = append(nestedTools, nestedToolItem)
				}
			}
		}

		// Recursively load nested tool calls for any agent tools within.
		nestedMessageItems := make([]chat.MessageItem, len(nestedTools))
		for i, nt := range nestedTools {
			nestedMessageItems[i] = nt
		}
		m.loadNestedToolCalls(nestedMessageItems)

		// Set nested tools on the parent.
		nestedContainer.SetNestedTools(nestedTools)

		// Populate drill-in state and stats from the loaded messages so
		// that sessions restored from the DB have working navigation and
		// accurate collapsed stats. During a live session these are set
		// incrementally via handleChildSessionMessage / updateAgentItemStats.
		if da, ok := item.(chat.DrillableAgent); ok {
			da.SetChildSessionID(agentSessionID)
			da.SetHasChildMessages(true)

			// Derive turn and tool call counts from the loaded messages.
			for _, nm := range nestedMsgPtrs {
				if nm.Role == message.Assistant {
					da.IncrementTurns()
					da.SetModel(nm.Model)
				}
				da.IncrementToolCalls(len(nm.ToolCalls()))
			}

			// Populate token/cost stats and timestamps: a linked task
			// call's own, otherwise the child session's.
			if sess, err := m.com.Workspace.GetSession(context.Background(), agentSessionID); err == nil {
				m.features.calls.SeenCost(agentSessionID, sess.Cost)
				if ownsChild {
					// Live activity after the reload belongs to this
					// resume, not to the call that created the child.
					m.features.calls.LoadedResume(agentSessionID, callID, time.Unix(call.CreatedAt, 0), max(sess.Cost-call.Cost, 0))
				}
				stats := loadedCallStats(sess, call, linked)
				da.SetTokens(sess.PromptTokens + sess.CompletionTokens)
				da.SetCost(stats.cost)
				if !stats.startedAt.IsZero() {
					da.SetStartedAt(stats.startedAt)
				}
				if tmi, ok := item.(chat.ToolMessageItem); ok && tmi.HasResult() && !stats.finishedAt.IsZero() {
					da.SetFinishedAt(stats.finishedAt)
				}
			}
		}
	}
}

// appendSessionMessage appends a new message to the root session chat. It is a
// thin wrapper around appendSessionMessageToChat.
func (m *UI) appendSessionMessage(msg message.Message) tea.Cmd {
	return m.appendSessionMessageToChat(m.chat, msg)
}

// appendSessionMessageToChat appends a new message to the given chat. If the
// message is a tool result it will update the corresponding tool call message.
// Auto-scroll only fires when c is the currently visible chat.
func (m *UI) appendSessionMessageToChat(c *Chat, msg message.Message) tea.Cmd {
	var cmds []tea.Cmd

	existing := c.MessageItem(msg.ID)
	if existing != nil {
		// Message already exists, skip.
		return nil
	}

	switch msg.Role {
	case message.User:
		m.lastUserMessageTime = msg.CreatedAt
		items := chat.ExtractMessageItems(m.com.Styles, &msg, nil, m.toolItemOptions(), m.diagrams)
		m.loadNestedToolCalls(items)
		c.AppendMessages(items...)
		// Only auto-scroll if this chat is currently visible.
		if c == m.activeChat() {
			c.ScrollToBottom()
		}
	case message.Assistant:
		items := chat.ExtractMessageItems(m.com.Styles, &msg, nil, m.toolItemOptions(), m.diagrams)
		c.AppendMessages(items...)
		// Only auto-scroll if this chat is currently visible.
		if c == m.activeChat() && c.Follow() {
			c.ScrollToBottom()
		}
		if chat.HasInfoFooter(&msg) {
			infoItem := chat.NewAssistantInfoItem(m.com.Styles, &msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
			c.AppendMessages(infoItem)
			if c == m.activeChat() && c.Follow() {
				c.ScrollToBottom()
			}
		}
	case message.Tool:
		for _, tr := range msg.ToolResults() {
			toolItem := c.MessageItem(tr.ToolCallID)
			if toolItem == nil {
				// We should have an item.
				continue
			}
			if toolMsgItem, ok := toolItem.(chat.ToolMessageItem); ok {
				hadResult := toolMsgItem.HasResult()
				toolMsgItem.SetResult(&tr)
				// Record finish time for elapsed-time display on agent
				// items. The result arriving is the execution-finished
				// signal; ToolCall().Finished only means the input JSON
				// finished streaming.
				if !hadResult {
					if da, ok := toolItem.(chat.DrillableAgent); ok {
						da.SetFinishedAt(time.Now())
					}
				}
				// Only auto-scroll if this chat is currently visible.
				if c == m.activeChat() && c.Follow() {
					c.ScrollToBottom()
				}
			}
		}
	}
	return tea.Sequence(cmds...)
}

func (m *UI) handleClickFocus(msg tea.MouseClickMsg) (cmd tea.Cmd) {
	switch {
	case m.state != uiChat:
		return nil
	case m.focus != uiFocusSidebar && image.Pt(msg.X, msg.Y).In(m.layout.sidebar) && m.sidebarScrollable:
		m.focus = uiFocusSidebar
		m.textarea.Blur()
		m.activeChat().Blur()
		return nil
	case m.focus != uiFocusEditor && image.Pt(msg.X, msg.Y).In(m.layout.editor):
		m.focus = uiFocusEditor
		cmd = m.textarea.Focus()
		m.sidebarScrollbarVisible = false
		m.activeChat().Blur()
	case m.focus != uiFocusMain && image.Pt(msg.X, msg.Y).In(m.layout.main):
		m.focus = uiFocusMain
		m.sidebarScrollbarVisible = false
		m.textarea.Blur()
		m.activeChat().Focus()
	}
	return cmd
}

// applySessionMessageEvent applies a message event for the current session to
// the root chat. Re-applying an event is harmless: creates skip messages the
// chat already holds and updates overwrite with the event's state.
func (m *UI) applySessionMessageEvent(event pubsub.Event[message.Message]) tea.Cmd {
	var cmds []tea.Cmd
	switch event.Type {
	case pubsub.CreatedEvent:
		cmds = append(cmds, m.appendSessionMessage(event.Payload))
		cmds = append(cmds, m.startElapsedTickForBackgroundResult(event.Payload))
	case pubsub.UpdatedEvent:
		cmds = append(cmds, m.updateSessionMessage(event.Payload))
		cmds = append(cmds, m.startElapsedTickForBackgroundResult(event.Payload))
		cmds = append(cmds, m.startElapsedTickForToolStart(event.Payload))
	case pubsub.DeletedEvent:
		m.chat.RemoveMessage(event.Payload.ID)
	}
	return tea.Batch(cmds...)
}

// updateSessionMessage updates an existing message in the root session chat.
// It is a thin wrapper around updateSessionMessageToChat.
func (m *UI) updateSessionMessage(msg message.Message) tea.Cmd {
	return m.updateSessionMessageToChat(m.chat, msg)
}

// updateSessionMessageToChat updates an existing message in the given chat.
// When an assistant message is updated it may include updated tool calls as
// well — each tool call message is created or updated accordingly.
// Auto-scroll only fires when c is the currently visible chat.
func (m *UI) updateSessionMessageToChat(c *Chat, msg message.Message) tea.Cmd {
	var cmds []tea.Cmd
	existingItem := c.MessageItem(msg.ID)

	// Activity on a message means it is live again, so a spinner frozen by
	// a non-busy session reload may move.
	c.UnfreezeSpinners(msg.ID)
	for _, tc := range msg.ToolCalls() {
		c.UnfreezeSpinners(tc.ID)
	}

	if existingItem != nil {
		switch item := existingItem.(type) {
		case *chat.AssistantMessageItem:
			item.SetMessage(&msg)
		case *chat.CompactionItem:
			item.SetMessage(&msg)
		}
		// A message that just finished with diagrams becomes several
		// nodes; see chat.NewAssistantMessageItems.
		c.SyncAssistantSegments(m.com.Styles, &msg, m.diagrams)
	}

	shouldRenderAssistant := chat.ShouldRenderAssistantMessage(&msg)
	isEndTurn := msg.FinishPart() != nil && msg.FinishPart().Reason == message.FinishReasonEndTurn
	// If the message of the assistant does not have any response just tool
	// calls we need to remove it, but keep the info item for end-of-turn
	// renders so the footer (model/provider/duration) remains visible when,
	// for example, a hook halts the turn.
	if !shouldRenderAssistant && len(msg.ToolCalls()) > 0 && existingItem != nil {
		c.RemoveMessage(msg.ID)
		if !isEndTurn {
			if infoItem := c.MessageItem(chat.AssistantInfoID(msg.ID)); infoItem != nil {
				c.RemoveMessage(chat.AssistantInfoID(msg.ID))
			}
		}
	}

	if chat.HasInfoFooter(&msg) {
		if infoItem := c.MessageItem(chat.AssistantInfoID(msg.ID)); infoItem == nil {
			newInfoItem := chat.NewAssistantInfoItem(m.com.Styles, &msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
			c.AppendMessages(newInfoItem)
		}
	}

	var items []chat.MessageItem
	for _, tc := range msg.ToolCalls() {
		existingToolItem := c.MessageItem(tc.ID)
		if toolItem, ok := existingToolItem.(chat.ToolMessageItem); ok {
			existingToolCall := toolItem.ToolCall()
			tc.StartedAt = applyToolStart(toolItem, tc.StartedAt)
			// Only update if finished state, input or start time changed
			// to avoid clearing the cache.
			if (tc.Finished && !existingToolCall.Finished) || tc.Input != existingToolCall.Input || tc.StartedAt != existingToolCall.StartedAt {
				toolItem.SetToolCall(tc)
			}
		}
		if existingToolItem == nil {
			item := chat.NewToolMessageItem(m.com.Styles, msg.ID, tc, nil, false, m.toolItemOptions().ForSession(msg.SessionID))
			chat.SetToolMessageCreatedAt(item, msg.CreatedAt)
			items = append(items, item)
		}
	}

	// Appending lays the chat out again. With nothing to append, the
	// message's text or finish may still have moved its turn's fold.
	if len(items) > 0 {
		c.AppendMessages(items...)
	} else {
		c.Refold()
	}
	// Only auto-scroll if this chat is currently visible.
	if c == m.activeChat() && c.Follow() {
		c.ScrollToBottomAndSelectLast()
	}

	return tea.Sequence(cmds...)
}

// tickElapsedTime returns a command that fires tickElapsedTimeMsg after one
// second.
func tickElapsedTime() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		return tickElapsedTimeMsg{}
	})
}

// invalidateRunningAgentCaches clears the render cache on any running
// NestedToolContainer items in the root chat and all drill-stack chats so
// that the next draw reflects live state. It returns true if at least one
// running agent was found, allowing the caller to skip a separate detection
// pass.
func (m *UI) invalidateRunningAgentCaches() bool {
	found := invalidateRunningAgentsInChat(m.chat)
	for _, entry := range m.drillStack {
		found = invalidateRunningAgentsInChat(entry.chat) || found
	}
	return found
}

// invalidateRunningAgentsInChat clears the render cache on any running
// NestedToolContainer items in the given chat. It performs detection and
// invalidation in a single pass, returning true when at least one running
// item was found.
func invalidateRunningAgentsInChat(c *Chat) bool {
	found := false
	for i := range c.Len() {
		item := c.ItemAt(i)
		mi, ok := item.(chat.MessageItem)
		if !ok {
			continue
		}
		if _, ok := mi.(chat.NestedToolContainer); !ok {
			continue
		}
		tmi, ok := mi.(chat.ToolMessageItem)
		if !ok {
			continue
		}
		if tmi.Status() == chat.ToolStatusRunning {
			chat.ClearItemCaches([]chat.MessageItem{mi})
			found = true
		}
	}
	return found
}

// handleChildSessionMessage handles messages from child sessions (agent tools).
func (m *UI) handleChildSessionMessage(event pubsub.Event[message.Message]) tea.Cmd {
	var cmds []tea.Cmd

	// Find the agent tool item that started this child session, in the
	// root chat or in a drilled-in session.
	childSessionID := event.Payload.SessionID
	var agentItem chat.NestedToolContainer
	item, owner := m.findAgentToolItem(childSessionID)
	if item != nil {
		if agent, ok := item.(chat.NestedToolContainer); ok {
			agentItem = agent
		}
	}

	if agentItem == nil {
		return nil
	}
	// The subagent is producing messages, so its parent is live again.
	owner.UnfreezeSpinners(item.ID())

	// Set the child session ID and mark that messages have arrived so the
	// collapsed stats view and drill-in navigation can activate. This runs
	// for every child message (including text-only ones) so that agents
	// which never make tool calls still transition out of the pending
	// state and support drill-in.
	if da, ok := agentItem.(chat.DrillableAgent); ok {
		da.SetChildSessionID(childSessionID)
		da.SetStartedAt(time.Now())
		da.SetHasChildMessages(true)
	}

	// Nothing more to do when the message has no tool calls or results.
	if len(event.Payload.ToolCalls()) == 0 && len(event.Payload.ToolResults()) == 0 {
		// Start the elapsed-time tick if this is the first child message.
		if !m.elapsedTickRunning {
			m.elapsedTickRunning = true
			cmds = append(cmds, tickElapsedTime())
		}
		return tea.Sequence(cmds...)
	}

	// Get existing nested tools.
	nestedTools := agentItem.NestedTools()

	// Update or create nested tool calls.
	for _, tc := range event.Payload.ToolCalls() {
		found := false
		for _, existingTool := range nestedTools {
			if existingTool.ToolCall().ID == tc.ID {
				existingTool.SetToolCall(tc)
				found = true
				break
			}
		}
		if !found {
			// Create a new nested tool item.
			nestedItem := chat.NewToolMessageItem(m.com.Styles, event.Payload.ID, tc, nil, false, m.toolItemOptions())
			chat.SetToolMessageCreatedAt(nestedItem, event.Payload.CreatedAt)
			if simplifiable, ok := nestedItem.(chat.Compactable); ok {
				simplifiable.SetCompact(true)
			}
			nestedTools = append(nestedTools, nestedItem)
		}
	}

	// Update nested tool results.
	for _, tr := range event.Payload.ToolResults() {
		for _, nestedTool := range nestedTools {
			if nestedTool.ToolCall().ID == tr.ToolCallID {
				nestedTool.SetResult(&tr)
				break
			}
		}
	}

	// Update the agent item with the new nested tools.
	agentItem.SetNestedTools(nestedTools)

	// Map the nested tool IDs to their container.
	owner.UpdateNestedToolIDs(item.ID())

	if owner.Follow() {
		owner.ScrollToBottomAndSelectLast()
	}

	// Start the elapsed-time tick when the first child session message arrives.
	if !m.elapsedTickRunning {
		m.elapsedTickRunning = true
		cmds = append(cmds, tickElapsedTime())
	}

	return tea.Sequence(cmds...)
}

// updateAgentItemStats increments the turn and tool-call counters on the
// parent agent item that owns childSessionID. It searches both the root chat
// and every drill-stack chat so nested drill-ins are covered.
func (m *UI) updateAgentItemStats(childSessionID string, event pubsub.Event[message.Message]) {
	item, _ := m.findAgentToolItem(childSessionID)
	if item == nil {
		return
	}

	da, ok := item.(chat.DrillableAgent)
	if !ok {
		return
	}

	// Count assistant-role message creations as turns.
	if event.Type == pubsub.CreatedEvent && event.Payload.Role == message.Assistant {
		da.IncrementTurns()
	}

	// Record the model used by the child agent so the collapsed view can
	// display it even when the task call had no explicit model override.
	// Unlike IncrementTurns this is not gated on CreatedEvent: the call is
	// idempotent, and running on updates also covers providers that only
	// populate the model on a later message update.
	if event.Payload.Role == message.Assistant {
		da.SetModel(event.Payload.Model)
	}

	// Count tool calls with deduplication via CountedToolIDs to avoid
	// double-counting when UpdatedEvent repeats the same tool calls.
	counted := da.CountedToolIDs()
	newCount := 0
	for _, tc := range event.Payload.ToolCalls() {
		if !counted[tc.ID] {
			counted[tc.ID] = true
			newCount++
		}
	}
	if newCount > 0 {
		da.IncrementToolCalls(newCount)
	}
}

// updateAgentItemSessionStats propagates token, cost, and timestamp data from
// a child session update onto the parent agent item that owns that session.
func (m *UI) updateAgentItemSessionStats(s session.Session) {
	stats := m.features.calls.CallStats(s)
	_, toolCallID, ok := m.com.Workspace.ParseAgentToolSessionID(stats.callID)
	if !ok {
		return
	}

	item := m.findMessageItem(toolCallID)
	if item == nil {
		return
	}

	if da, ok := item.(chat.DrillableAgent); ok {
		da.SetTokens(s.PromptTokens + s.CompletionTokens)
		da.SetCost(stats.cost)
		if !stats.startedAt.IsZero() {
			da.SetStartedAt(stats.startedAt)
		}
		if tmi, ok := item.(chat.ToolMessageItem); ok && tmi.HasResult() && s.UpdatedAt > s.CreatedAt {
			da.SetFinishedAt(time.Unix(s.UpdatedAt, 0))
		}
	}
}

// mergeLiveItems builds a subagent chat's items from a load snapshot and
// the items c already holds. Events reach c from the moment of the
// drill-in, so its items are never older than the snapshot, and keeping
// them preserves the identity that thinking and tool drill-ins point at,
// plus live-only state such as a tool awaiting permission. Two kinds of
// loaded item still win:
//   - Agents: only the snapshot fills in their nested tools and child
//     session.
//   - Tools whose result the live item lacks: an assistant update can
//     create the live tool item after its result was saved.
//
// Items in c the snapshot lacks are appended, since they arrived after it.
func mergeLiveItems(loaded []chat.MessageItem, c *Chat) []chat.MessageItem {
	ids := make(map[string]struct{}, len(loaded))
	for k, item := range loaded {
		ids[item.ID()] = struct{}{}
		live := c.MessageItem(item.ID())
		if live == nil {
			continue
		}
		if _, isAgent := live.(chat.NestedToolContainer); isAgent {
			continue
		}
		if loadedTool, ok := item.(chat.ToolMessageItem); ok && loadedTool.HasResult() {
			if liveTool, ok := live.(chat.ToolMessageItem); ok && !liveTool.HasResult() {
				continue
			}
		}
		loaded[k] = live
	}
	for _, item := range c.MessageItems() {
		if _, ok := ids[item.ID()]; !ok {
			loaded = append(loaded, item)
		}
	}
	return loaded
}

// loadAgentDrillInSession asynchronously loads the messages and session
// metadata for a drilled-in child session. It never does IO in Update —
// all work happens inside the returned tea.Cmd.
func (m *UI) loadAgentDrillInSession(sessionID string) tea.Cmd {
	// Capture workspace reference locally to avoid holding a pointer to
	// the full UI model inside the command closure.
	ws := m.com.Workspace
	return func() tea.Msg {
		msgs, err := ws.ListMessages(context.Background(), sessionID)
		if err != nil {
			return util.ReportError(err)()
		}
		sess, err := ws.GetSession(context.Background(), sessionID)
		if err != nil {
			// Non-fatal — session metadata (tokens/cost) won't be available.
			return agentDrillInSessionLoadedMsg{
				sessionID: sessionID,
				messages:  msgs,
			}
		}
		return agentDrillInSessionLoadedMsg{
			sessionID: sessionID,
			messages:  msgs,
			session:   &sess,
		}
	}
}

// messagesToChatItems converts a slice of messages into renderable chat items
// using the same pipeline as the root session. Nested tool calls are loaded
// synchronously (matching the existing setSessionMessages behaviour).
func (m *UI) messagesToChatItems(msgs []message.Message) []chat.MessageItem {
	msgPtrs := make([]*message.Message, len(msgs))
	for i := range msgs {
		msgPtrs[i] = &msgs[i]
	}
	toolResultMap := chat.BuildToolResultMap(msgPtrs)
	var lastUserMessageTime int64
	if len(msgPtrs) > 0 {
		lastUserMessageTime = msgPtrs[0].CreatedAt
	}

	items := make([]chat.MessageItem, 0, len(msgs)*2)
	for _, msg := range msgPtrs {
		switch msg.Role {
		case message.User:
			lastUserMessageTime = msg.CreatedAt
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.toolItemOptions(), m.diagrams)...)
		case message.Assistant:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.toolItemOptions(), m.diagrams)...)
			if chat.HasInfoFooter(msg) {
				infoItem := chat.NewAssistantInfoItem(
					m.com.Styles, msg, m.com.Config(),
					time.Unix(lastUserMessageTime, 0),
				)
				items = append(items, infoItem)
			}
		default:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.toolItemOptions(), m.diagrams)...)
		}
	}

	m.loadNestedToolCalls(items)
	return items
}

func (m *UI) handleDialogMsg(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	action := m.dialog.Update(msg)
	if action == nil {
		return tea.Batch(cmds...)
	}

	if cmd, ok := m.features.handleAction(action); ok {
		return cmd
	}

	isOnboarding := m.state == uiOnboarding

	switch msg := action.(type) {
	// Generic dialog messages
	case dialog.ActionClose:
		if isOnboarding && m.dialog.ContainsDialog(dialog.ModelsID) {
			break
		}

		if m.dialog.ContainsDialog(dialog.FilePickerID) {
			defer fimage.ResetCache()
		}

		m.dialog.CloseFrontDialog()

		if isOnboarding {
			if cmd := m.openModelsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}

		if m.focus == uiFocusEditor {
			cmds = append(cmds, m.textarea.Focus())
		}
	case dialog.ActionCmd:
		if msg.Cmd != nil {
			cmds = append(cmds, msg.Cmd)
		}

	// Session dialog messages.
	case dialog.ActionSelectSession:
		if m.reloading {
			cmds = append(cmds, util.ReportWarn(reloadInProgressMsg))
			break
		}
		m.dialog.CloseDialog(dialog.SessionsID)
		m.clearDrillStack()
		cmds = append(cmds, m.loadSession(msg.Session.ID))

	// Open dialog message.
	case dialog.ActionOpenDialog:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openDialog(msg.DialogID); cmd != nil {
			cmds = append(cmds, cmd)
		}

	// Command dialog messages.
	case dialog.ActionToggleYoloMode:
		m.cycleYoloLevel()
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionCycleBouncerMode:
		next := m.cycleBouncerMode()
		cmds = append(cmds, util.CmdHandler(util.NewInfoMsg("Bouncer: "+string(next))))
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleNotifications:
		cfg := m.com.Config()
		if cfg != nil && cfg.Options != nil {
			disabled := !cfg.Options.DisableNotifications
			cfg.Options.DisableNotifications = disabled
			if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.disable_notifications", disabled); err != nil {
				cmds = append(cmds, util.ReportError(err))
			} else {
				status := "enabled"
				if disabled {
					status = "disabled"
				}
				cmds = append(cmds, util.CmdHandler(util.NewInfoMsg("Notifications "+status)))
			}
		}
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionNewSession:
		if m.isRootBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
			break
		}
		if cmd := m.newSession(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionSummarize:
		if m.isRootBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before summarizing session..."))
			break
		}
		cmds = append(cmds, func() tea.Msg {
			err := m.com.Workspace.AgentSummarize(context.Background(), msg.SessionID)
			if err != nil && !errors.Is(err, context.Canceled) {
				return util.ReportError(err)()
			}
			return nil
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionRenameSession:
		if msg.Title == "" {
			// Open the Arguments dialog to collect the new title.
			m.dialog.CloseFrontDialog()
			var currentTitle string
			if m.session != nil {
				currentTitle = m.session.Title
			}
			argsDialog := dialog.NewArguments(
				m.com,
				"Rename Session",
				"",
				[]commands.Argument{
					{ID: "title", Title: "New Title", DefaultValue: currentTitle, Required: true},
				},
				msg,
			)
			m.dialog.OpenDialog(argsDialog)
			break
		}
		if m.session != nil {
			sessionID := m.session.ID
			title := msg.Title
			cmds = append(cmds, func() tea.Msg {
				err := m.com.Workspace.RenameSession(context.Background(), sessionID, title, true)
				if err != nil {
					return util.ReportError(err)()
				}
				return nil
			})
		}
		m.dialog.CloseFrontDialog()
	case dialog.ActionSetSessionPin:
		m.dialog.CloseDialog(dialog.PinID)
		cmds = append(cmds, m.setSessionPinCmd(msg))
	case dialog.ActionRegenerateTitle:
		if m.session == nil {
			break
		}
		if m.isRootBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before regenerating title..."))
			break
		}
		sessionID := m.session.ID
		cmds = append(cmds, func() tea.Msg {
			err := m.com.Workspace.AgentRegenerateTitle(context.Background(), sessionID)
			if err != nil {
				return util.ReportError(err)()
			}
			return nil
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleHelp:
		m.status.ToggleHelp()
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionExternalEditor:
		if m.isTargetBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is working, please wait..."))
			break
		}
		cmds = append(cmds, m.openEditor(m.textarea.Value()))
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleCompactMode:
		cmds = append(cmds, m.toggleCompactMode())
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionTogglePills:
		if cmd := m.togglePillsExpanded(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleThinking:
		cmds = append(cmds, func() tea.Msg {
			cfg := m.com.Config()
			if cfg == nil {
				return util.ReportError(errors.New("configuration not found"))()
			}

			currentModel := cfg.Models[config.SelectedModelTypeLarge]
			currentModel.Think = !currentModel.Think
			if err := m.com.Workspace.UpdatePreferredModel(config.ScopeGlobal, config.SelectedModelTypeLarge, currentModel); err != nil {
				return util.ReportError(err)()
			}
			m.com.Workspace.UpdateAgentModel(context.TODO())
			status := "disabled"
			if currentModel.Think {
				status = "enabled"
			}
			return util.NewInfoMsg("Thinking mode " + status)
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleTransparentBackground:
		cmds = append(cmds, func() tea.Msg {
			cfg := m.com.Config()
			if cfg == nil {
				return util.ReportError(errors.New("configuration not found"))()
			}

			isTransparent := cfg.Options != nil && cfg.Options.TUI.Transparent != nil && *cfg.Options.TUI.Transparent
			newValue := !isTransparent
			if err := m.com.Workspace.SetTransparentBackground(config.ScopeGlobal, newValue); err != nil {
				return util.ReportError(err)()
			}
			m.isTransparent = newValue

			status := "disabled"
			if newValue {
				status = "enabled"
			}
			return util.NewInfoMsg("Transparent background " + status)
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleMouseSupport:
		cmds = append(cmds, m.toggleMouseSupport())
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleAnthropicAuthMode:
		cmds = append(cmds, m.toggleAnthropicAuthMode)
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionQuit:
		cmds = append(cmds, m.quit())
	case dialog.ActionQuitSettled:
		// The user answered the settle prompt. Mark it settled so choke
		// point B does not re-intercept, then persist (if needed) and
		// quit via a command. While the write is in flight, pinSettling
		// blocks quit requests from racing it.
		m.pinSettled = true
		if msg.Unpin || msg.NoteChanged {
			m.pinSettling = true
		}
		m.dialog.CloseDialog(dialog.QuitID)
		cmds = append(cmds, m.settlePinAndQuitCmd(msg))
	case dialog.ActionEnableDockerMCP:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.enableDockerMCP)
	case dialog.ActionDisableDockerMCP:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.disableDockerMCP)
	case dialog.ActionInitializeProject:
		if m.isRootBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before summarizing session..."))
			break
		}
		cmds = append(cmds, m.initializeProject())
		m.dialog.CloseDialog(dialog.CommandsID)

	case dialog.ActionSelectModel:
		if cmd := m.handleSelectModel(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionSelectReasoningEffort:
		if m.isForegroundBusy() {
			cmds = append(cmds, m.agentBusyWarning())
			break
		}

		cfg := m.com.Config()
		if cfg == nil {
			cmds = append(cmds, util.ReportError(errors.New("configuration not found")))
			break
		}

		currentModel := cfg.Models[config.SelectedModelTypeLarge]
		oldEffort := currentModel.ReasoningEffort
		currentModel.ReasoningEffort = msg.Effort
		if err := m.com.Workspace.UpdatePreferredModel(config.ScopeGlobal, config.SelectedModelTypeLarge, currentModel); err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}

		// Write a thinking_level_change metadata entry if the effort
		// actually changed. It goes through the session's queue onto its
		// current leaf.
		if oldEffort != msg.Effort {
			cmds = append(cmds, m.writeMetadataEntry(message.MessageTypeThinkingLevelChange,
				message.ThinkingLevelChangeContent{ThinkingLevel: msg.Effort}))
		}

		cmds = append(cmds, func() tea.Msg {
			m.com.Workspace.UpdateAgentModel(context.TODO())
			return util.NewInfoMsg("Reasoning effort set to " + msg.Effort)
		})
		m.dialog.CloseDialog(dialog.ReasoningID)
	case dialog.ActionPermissionResponse:
		m.dialog.CloseDialog(dialog.PermissionsID)
		m.showNextPrompt()
		switch msg.Action {
		case dialog.PermissionAllow:
			m.com.Workspace.PermissionGrant(msg.Permission)
		case dialog.PermissionAllowForSession:
			var sessionErr error
			for _, part := range splitPatterns(msg.Pattern) {
				if err := m.com.Workspace.PermissionGrantSession(msg.Permission.SessionID, msg.Permission.ToolName, part, config.PermissionAllow); err != nil && sessionErr == nil {
					sessionErr = err
				}
			}
			if sessionErr != nil {
				// The user's intent to allow the current request is
				// unambiguous; only storing the session rule failed.
				err := fmt.Errorf("session rule not saved (allowed once): %w", sessionErr)
				cmds = append(cmds, func() tea.Msg { return util.NewErrorMsg(err) })
			}
			m.com.Workspace.PermissionGrant(msg.Permission)
		case dialog.PermissionAllowForever:
			var grantErr error
			for _, part := range splitPatterns(msg.Pattern) {
				if err := m.com.Workspace.PermissionGrantForever(msg.Permission.ToolName, part, config.PermissionAllow, msg.Scope); err != nil && grantErr == nil {
					grantErr = err
				}
			}
			if grantErr != nil {
				// The user's intent to allow the current request is
				// unambiguous; only persisting the rule failed. Allow
				// once and make the reduced effect explicit.
				err := fmt.Errorf("permission rule not saved (allowed once): %w", grantErr)
				cmds = append(cmds, func() tea.Msg { return util.NewErrorMsg(err) })
			}
			m.com.Workspace.PermissionGrant(msg.Permission)
		case dialog.PermissionDeny:
			m.com.Workspace.PermissionDeny(msg.Permission, msg.Reason)
		}

	case dialog.ActionFilePickerSelected:
		cmds = append(cmds, tea.Sequence(
			msg.Cmd(),
			func() tea.Msg {
				m.dialog.CloseDialog(dialog.FilePickerID)
				return nil
			},
			func() tea.Msg {
				fimage.ResetCache()
				return nil
			},
		))

	case dialog.ActionRunCustomCommand:
		if len(msg.Problems) > 0 {
			m.dialog.CloseFrontDialog()
			cmds = append(cmds, refuseBrokenCommand(msg.Name, msg.Problems))
			break
		}
		rawArguments, namedArgs := splitCustomCommandArgs(msg.Args)
		chiefCmd := m.paletteCommand(msg.Name, customCommandOf(msg))
		if m.chiefStartsLead(chiefCmd) {
			if refusal := chiefCommandRefusal(chiefCmd, rawArguments); refusal != "" {
				m.dialog.CloseFrontDialog()
				cmds = append(cmds, util.ReportInfo(refusal))
				break
			}
		}
		if customCommandNeedsArgumentDialog(msg) {
			m.dialog.CloseFrontDialog()
			argsDialog := dialog.NewArguments(
				m.com,
				customCommandArgsTitle,
				customCommandArgsDescription(msg),
				customCommandDialogArguments(msg),
				msg, // Pass the action as the result
			)
			m.dialog.OpenDialog(argsDialog)
			break
		}
		if m.chiefStartsLead(chiefCmd) {
			request := commands.FormatCommandRequestXML(chiefCmd.SlashName(), nil, rawArguments)
			line, _ := commands.CollapseCommandRequestXML(request)
			cmds = append(cmds, m.sendInput(request, agent.QueuedInput{Text: line}))
			m.dialog.CloseFrontDialog()
			break
		}
		// Expand resolves skills through ActiveSkillByName, an in-memory
		// lookup (no IO), so it is safe in Update. If it ever becomes an
		// RPC, this must move to a tea.Cmd.
		expansion := commands.Expand(customCommandOf(msg), rawArguments, namedArgs, m.com.Workspace.ActiveSkillByName)
		cmds = append(cmds, m.sendMessage(expansion.Message()))
		m.dialog.CloseFrontDialog()
	case dialog.ActionRunMCPPrompt:
		if len(msg.Arguments) > 0 && msg.Args == nil {
			m.dialog.CloseFrontDialog()
			title := cmp.Or(msg.Title, "MCP Prompt Arguments")
			argsDialog := dialog.NewArguments(
				m.com,
				title,
				msg.Description,
				msg.Arguments,
				msg, // Pass the action as the result
			)
			m.dialog.OpenDialog(argsDialog)
			break
		}
		cmds = append(cmds, m.runMCPPrompt(msg.ClientID, msg.PromptID, msg.Args))
	case dialog.ActionNavigateTree:
		m.dialog.CloseFrontDialog()
		if cmd := m.handleNavigateTree(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case dialog.ActionReturnToPreBranch:
		m.dialog.CloseFrontDialog()
		cmds = append(cmds, m.beginBranchReturn(msg.Pending))

	case dialog.ActionReloadConfig:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.reloadConfig())
	case dialog.ActionReloadInstance:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.startReloadInstance())
	case dialog.ActionReloadInstanceConfirm:
		cmds = append(cmds, m.confirmReloadInstance())
	case dialog.ActionReloadInstanceCancel:
		cmds = append(cmds, m.cancelReloadInstance())
	case dialog.ActionAttachSkill:
		if m.slashACOpen {
			m.closeSlashAC(true)
		}
		m.dialog.CloseDialog(dialog.CommandsID)
		m.dialog.CloseDialog(dialog.SkillPickerID)
		m.attachments.Update(attachments.SkillAttachment{
			Name:         msg.Name,
			Instructions: msg.Instructions,
			Source:       msg.Source,
		})
	case dialog.ActionHardToggleMCP:
		ws := m.com.Workspace
		name := msg.ServerName
		enable := msg.Enable
		cmds = append(cmds, func() tea.Msg {
			var err error
			if enable {
				err = ws.EnableMCP(context.Background(), name)
			} else {
				err = ws.DisableMCP(name)
			}
			if err != nil {
				slog.Error("Failed to toggle MCP", "name", name, "enable", enable, "error", err)
			}
			return nil
		})
	case dialog.ActionStartMCPAuth:
		cmds = append(cmds, m.startMCPAuth(msg.ServerName))
	case dialog.ActionRetryMCPAuth:
		cmds = append(cmds, m.retryMCPAuth(msg.ServerName))
	case dialog.ActionCloseOAuth:
		// Like ActionClose, plus a cleanup command that cancels the
		// in-flight sign-in so no poller or loopback listener is left.
		m.dialog.CloseFrontDialog()
		if msg.Cmd != nil {
			cmds = append(cmds, msg.Cmd)
		}
		if m.state == uiOnboarding {
			cmds = append(cmds, m.openModelsDialog())
		}
	case dialog.ActionSelectAuthMethod:
		m.dialog.CloseDialog(dialog.AuthMethodID)
		if cmd := m.openAuthenticationDialogWithMethod(msg.Provider, msg.Model, msg.ModelType, msg.UseOAuth); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionCancelMCPAuth:
		m.cancelMCPAuth(msg.ServerName)
		m.dialog.CloseDialog(dialog.MCPAuthID)
	default:
		cmds = append(cmds, util.CmdHandler(msg))
	}

	return tea.Batch(cmds...)
}

// handleSelectModel performs the model selection.
// writeMetadataEntry returns a command that records part as a metadata
// entry of type kind at the tip of the current branch. It returns nil when
// there is no session or branch tip to attach the entry to, or when a
// feature guards the leaf (a branch summary is running).
func (m *UI) writeMetadataEntry(kind message.MessageType, part message.ContentPart) tea.Cmd {
	if m.session == nil || m.session.LeafMessageID == "" || m.features.blockNavigation() != nil {
		return nil
	}
	// The entry goes through the session's queue onto its leaf at that
	// point, which the workspace reads; the leaf seen here may be stale.
	ws, sessionID := m.com.Workspace, m.session.ID
	return func() tea.Msg {
		err := ws.WriteMetadataEntry(context.Background(), sessionID, message.CreateMessageParams{
			MessageType: kind,
			Parts:       []message.ContentPart{part},
		})
		if err != nil {
			slog.Error("Failed to write metadata entry", "type", kind, "error", err)
		}
		return nil
	}
}

func (m *UI) handleSelectModel(msg dialog.ActionSelectModel) tea.Cmd {
	var cmds []tea.Cmd

	// we ignore dialogs with the oauth id as they need to be able to be dismissed
	if m.isForegroundBusy() && !m.dialog.ContainsDialog(dialog.OAuthID) {
		return m.agentBusyWarning()
	}

	oldAgentModel := m.com.Workspace.AgentModel()

	cfg := m.com.Config()
	if cfg == nil {
		return util.ReportError(errors.New("configuration not found"))
	}

	var (
		providerID   = msg.Model.Provider
		isConfigured = func() bool { _, ok := cfg.Providers.Get(providerID); return ok }
		isOnboarding = m.state == uiOnboarding
	)

	if config.HasSubscriptionLogin(providerID) && !msg.ReAuthenticate {
		if cmd, handled := m.handleSubscriptionProviderSelect(msg); handled {
			return cmd
		}
	}

	if !isConfigured() || msg.ReAuthenticate {
		m.dialog.CloseDialog(dialog.ModelsID)
		if cmd := m.openAuthenticationDialog(msg.Provider, msg.Model, msg.ModelType); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return tea.Batch(cmds...)
	}

	if err := m.com.Workspace.UpdatePreferredModel(config.ScopeGlobal, msg.ModelType, msg.Model); err != nil {
		cmds = append(cmds, util.ReportError(err))
	} else {
		// Unlike upstream, no theme swap happens here on large-model
		// selection: this fork ships a single theme, so re-applying it
		// would only invalidate the markdown cache and re-render the
		// whole transcript for no visible change (upstream 173b2be6).
		if _, ok := cfg.Models[config.SelectedModelTypeSmall]; !ok {
			// Ensure small model is set is unset.
			smallModel := m.com.Workspace.GetDefaultSmallModel(providerID)
			if err := m.com.Workspace.UpdatePreferredModel(config.ScopeGlobal, config.SelectedModelTypeSmall, smallModel); err != nil {
				cmds = append(cmds, util.ReportError(err))
			}
		}

		// Write a model_change metadata entry if the large model actually
		// changed. It goes through the session's queue onto its current leaf.
		changed := oldAgentModel.ModelCfg.Provider != msg.Model.Provider || oldAgentModel.ModelCfg.Model != msg.Model.Model
		if msg.ModelType == config.SelectedModelTypeLarge && changed {
			cmds = append(cmds, m.writeMetadataEntry(message.MessageTypeModelChange,
				message.ModelChangeContent{Provider: msg.Model.Provider, ModelID: msg.Model.Model}))
		}
	}

	cmds = append(cmds, func() tea.Msg {
		if err := m.com.Workspace.UpdateAgentModel(context.TODO()); err != nil {
			return util.ReportError(err)
		}

		var (
			modelType = stringext.Capitalize(string(msg.ModelType))
			modelName = msg.Model.Model
		)
		if catwalkModel := cfg.GetModel(msg.Model.Provider, msg.Model.Model); catwalkModel != nil && catwalkModel.Name != "" {
			modelName = catwalkModel.Name
		}
		modelMsg := fmt.Sprintf("%s model changed to %s", modelType, modelName)

		return util.NewInfoMsg(modelMsg)
	})

	m.dialog.CloseDialog(dialog.APIKeyInputID)
	m.dialog.CloseDialog(dialog.OAuthID)
	m.dialog.CloseDialog(dialog.ModelsID)

	if isOnboarding {
		m.setState(uiLanding, uiFocusEditor)
		m.com.Config().SetupAgents()
		if err := m.com.Workspace.InitOrchestratorAgent(context.TODO()); err != nil {
			cmds = append(cmds, util.ReportError(err))
		}
	}

	return tea.Batch(cmds...)
}

// handleSubscriptionProviderSelect handles choosing an OpenAI or xAI
// model, providers that hold exactly one credential: an account sign-in
// (ChatGPT or Grok) or an API key. It reports whether it took over.
func (m *UI) handleSubscriptionProviderSelect(msg dialog.ActionSelectModel) (tea.Cmd, bool) {
	providerID := msg.Model.Provider
	pc, _ := m.com.Config().Providers.Get(providerID)
	signedIn := pc.OAuthToken != nil

	if !signedIn && !pc.HasAPIKey(m.com.Workspace.Resolver()) {
		// No credential yet: ask how to authenticate.
		m.dialog.CloseDialog(dialog.ModelsID)
		return m.openAuthenticationDialog(msg.Provider, msg.Model, msg.ModelType), true
	}
	if !signedIn {
		return nil, false
	}

	// A sign-in swaps the catalog for the plan's, so a model picked before
	// signing in may not exist any more. Reopen the list and say so rather
	// than silently selecting something else.
	if msg.Model.Model == "" || pc.FindModel(msg.Model.Model) == nil {
		m.dialog.CloseDialog(dialog.OAuthID)
		m.dialog.CloseDialog(dialog.AuthMethodID)
		m.dialog.CloseDialog(dialog.ModelsID)
		var cmds []tea.Cmd
		if msg.Model.Model != "" {
			cmds = append(cmds, util.ReportWarn(fmt.Sprintf(
				"%s isn't offered by your %s account; choose another model",
				msg.Model.Model, cmp.Or(msg.Provider.Name, providerID),
			)))
		}
		cmds = append(cmds, m.openModelsDialog())
		return tea.Batch(cmds...), true
	}
	return nil, false
}

func (m *UI) openAuthenticationDialog(provider catwalk.Provider, model config.SelectedModel, modelType config.SelectedModelType) tea.Cmd {
	var (
		dlg dialog.Dialog
		cmd tea.Cmd

		isOnboarding = m.state == uiOnboarding
	)

	switch {
	case config.HasSubscriptionLogin(string(provider.ID)):
		pc, _ := m.com.Config().Providers.Get(string(provider.ID))
		switch {
		case pc.OAuthToken != nil:
			// Re-authenticating while the account login is in force.
			dlg, cmd = m.newSubscriptionOAuth(provider, model, modelType)
		case !pc.HasAPIKey(m.com.Workspace.Resolver()):
			// No credential at all: let the user pick the method.
			dlg = dialog.NewAuthMethod(m.com, isOnboarding, provider, model, modelType)
		default:
			// An API key is the credential in force: edit it.
			dlg, cmd = dialog.NewAPIKeyInput(m.com, isOnboarding, provider, model, modelType)
		}
	default:
		dlg, cmd = dialog.NewAPIKeyInput(m.com, isOnboarding, provider, model, modelType)
	}

	if m.dialog.ContainsDialog(dlg.ID()) {
		m.dialog.BringToFront(dlg.ID())
		return nil
	}

	m.dialog.OpenDialogWithGrace(dlg)
	return cmd
}

// newSubscriptionOAuth opens the account sign-in for OpenAI (ChatGPT) or
// xAI (Grok).
func (m *UI) newSubscriptionOAuth(provider catwalk.Provider, model config.SelectedModel, modelType config.SelectedModelType) (dialog.Dialog, tea.Cmd) {
	isOnboarding := m.state == uiOnboarding
	if provider.ID == catwalk.InferenceProviderXAI {
		return dialog.NewOAuthGrok(m.com, isOnboarding, provider, model, modelType)
	}
	return dialog.NewOAuthOpenAI(m.com, isOnboarding, provider, model, modelType)
}

// openAuthenticationDialogWithMethod opens the dialog for the method the
// user picked in the auth method chooser. The model they selected rides
// through the sign-in so it can be applied afterwards if the plan offers
// it.
func (m *UI) openAuthenticationDialogWithMethod(provider catwalk.Provider, model config.SelectedModel, modelType config.SelectedModelType, useOAuth bool) tea.Cmd {
	var (
		dlg dialog.Dialog
		cmd tea.Cmd
	)
	if useOAuth {
		dlg, cmd = m.newSubscriptionOAuth(provider, model, modelType)
	} else {
		dlg, cmd = dialog.NewAPIKeyInput(m.com, m.state == uiOnboarding, provider, model, modelType)
	}
	if m.dialog.ContainsDialog(dlg.ID()) {
		m.dialog.BringToFront(dlg.ID())
		return nil
	}
	m.dialog.OpenDialogWithGrace(dlg)
	return cmd
}

func (m *UI) handleKeyPressMsg(msg tea.KeyPressMsg) tea.Cmd {
	var cmds []tea.Cmd

	handleGlobalKeys := func(msg tea.KeyPressMsg) bool {
		switch {
		case key.Matches(msg, m.keyMap.Help):
			m.status.ToggleHelp()
			m.updateLayoutAndSize()
			return true
		case key.Matches(msg, m.keyMap.Commands):
			if cmd := m.openCommandsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Models):
			if cmd := m.openModelsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Sessions):
			if cmd := m.openSessionsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Chat.Details) && m.isCompact:
			m.detailsOpen = !m.detailsOpen
			m.updateLayoutAndSize()
			return true
		case key.Matches(msg, m.keyMap.Chat.EndFollow):
			if m.state == uiChat && m.hasSession() {
				m.activeChat().ScrollToBottomAndSelectLast()
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.ToggleSidebar):
			if m.canToggleSidebar() {
				cmds = append(cmds, m.toggleCompactMode())
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.TogglePills):
			if m.state == uiChat && m.hasSession() {
				if cmd := m.togglePillsExpanded(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.PillLeft):
			if m.state == uiChat && m.hasSession() && m.pillsExpanded && m.focus != uiFocusEditor && !m.isDrilledIn() {
				if cmd := m.switchPillSection(-1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.PillRight):
			if m.state == uiChat && m.hasSession() && m.pillsExpanded && m.focus != uiFocusEditor && !m.isDrilledIn() {
				if cmd := m.switchPillSection(1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Suspend):
			if m.isAgentBusy() {
				cmds = append(cmds, m.agentBusyWarning())
				return true
			}
			cmds = append(cmds, tea.Suspend)
			return true
		case key.Matches(msg, m.keyMap.ToggleYolo):
			next := m.cycleYoloLevel()
			status := "disabled"
			if next != config.YoloOff {
				status = "enabled (" + next.String() + ")"
			}
			cmds = append(cmds, util.ReportInfo("Yolo mode "+status))
			return true
		case key.Matches(msg, m.keyMap.CycleBouncer):
			cmds = append(cmds, m.handleCycleBouncerKey())
			return true
		default:
			if cmd, ok := m.features.handleKey(msg); ok {
				cmds = append(cmds, cmd)
				return true
			}
		}
		return false
	}

	if key.Matches(msg, m.keyMap.Quit) && !m.dialog.ContainsDialog(dialog.QuitID) {
		if m.state == uiChat || m.state == uiLanding {
			// Priority 1: Close popup.
			if m.slashACOpen {
				m.closeSlashAC(true)
				return tea.Batch(cmds...)
			}
			if m.completionsOpen {
				m.closeCompletions()
				return tea.Batch(cmds...)
			}
			// Priority 2: Exit attachment delete mode.
			if m.attachments.IsDeleting() {
				m.attachments.ExitDeleteMode()
				return tea.Batch(cmds...)
			}
			// Priority 3: Clear text + attachments.
			if m.textarea.Value() != "" || m.attachments.HasContent() {
				m.textarea.SetValue("")
				m.attachments.Reset()
				return tea.Batch(cmds...)
			}
			// Priority 4: Cancel streaming agent (immediate, bypasses
			// two-phase Esc behavior).
			if cmd, ok := m.features.cancel(); ok {
				return tea.Batch(append(cmds, cmd)...)
			}
			if id := m.cancelTargetID(); m.isBusy(id) {
				m.isCanceling = false
				cmds = append(cmds, m.cancelSession(id))
				m.todoIsSpinning = false
				m.renderPills()
				return tea.Batch(cmds...)
			}
		}
		// Priority 5: Open quit dialog (empty input in chat/landing,
		// or any other state like onboarding/initialize).
		if cmd := m.openQuitDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return tea.Batch(cmds...)
	}

	// Route all messages to dialog if one is open.
	if m.dialog.HasDialogs() {
		return m.handleDialogMsg(msg)
	}

	if cmd, ok := m.features.preemptInput(msg); ok {
		return tea.Batch(append(cmds, cmd)...)
	}

	// Handle cancel key when the session Esc cancels is busy.
	if key.Matches(msg, m.keyMap.Chat.Cancel) {
		if cmd, ok := m.features.cancel(); ok {
			return tea.Batch(append(cmds, cmd)...)
		}
		if m.isBusy(m.cancelTargetID()) {
			if cmd := m.cancelAgent(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return tea.Batch(cmds...)
		}
	}

	switch m.state {
	case uiOnboarding:
		return tea.Batch(cmds...)
	case uiChat, uiLanding:
		switch m.focus {
		case uiFocusEditor:
			// Redirect to main focus when viewing a subagent — the editor is
			// disabled while drilled in.
			if m.isDrilledIn() {
				m.focus = uiFocusMain
				break
			}
			// Handle slash autocomplete keys before normal editor dispatch.
			if m.slashACOpen {
				switch {
				case key.Matches(msg, slashACUp):
					m.slashAC.MoveUp()
					return nil
				case key.Matches(msg, slashACDown):
					m.slashAC.MoveDown()
					return nil
				case key.Matches(msg, slashACEnter), key.Matches(msg, slashACTab):
					selected := m.slashAC.Selected()
					if selected == nil {
						// No matches — close the AC and fall through to
						// the normal editor dispatch so Enter submits.
						m.closeSlashAC(false)
						break
					}
					if selected.Type == autocomplete.SkillItem {
						// Attach skill inline — no tea.Cmd round-trip
						// needed since ActionAttachSkill is only handled
						// by handleDialogMsg which requires an open dialog.
						skillName := strings.TrimPrefix(selected.ID, "skill:")
						skill := m.activeSkills[skillName]
						m.closeSlashAC(true)
						if skill != nil {
							m.attachments.Update(attachments.SkillAttachment{
								Name:         skill.Name,
								Instructions: skill.Instructions,
								Source:       skill.Source,
							})
						}
						return nil
					}
					if selected.Type == autocomplete.BuiltinItem {
						// Builtins execute immediately on selection —
						// no argument step needed. Use the ID field
						// (always "builtin:<name>") for dispatch rather
						// than DisplayName to avoid silent failures if
						// display names ever diverge from execution keys.
						builtinName := strings.TrimPrefix(selected.ID, "builtin:")
						m.closeSlashAC(true)
						cmd := m.tryExecuteSlashCommand("/" + builtinName)
						if cmd != nil {
							return cmd
						}
						return nil
					}
					// Commands: fill the name into the textarea so the
					// user can add arguments before pressing Enter to
					// submit.
					name := selected.DisplayName
					if name == "" {
						name = selected.Name
					}
					m.closeSlashAC(false) // Keep text, we'll replace it.
					m.textarea.SetValue("/" + name + " ")
					m.textarea.MoveToEnd()
					return nil
				case key.Matches(msg, slashACEsc):
					m.closeSlashAC(true)
					return nil
				case key.Matches(msg, slashACCtrlP):
					// Ctrl+P opens palette regardless of autocomplete state.
					m.closeSlashAC(true)
					if cmd := m.openCommandsDialog(); cmd != nil {
						cmds = append(cmds, cmd)
					}
					return tea.Batch(cmds...)
				default:
					// Let the character through to the textarea, then update the query.
					prevHeight := m.textarea.Height()
					cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
					// Update autocomplete query from textarea content after "/".
					value := m.textarea.Value()
					if len(value) <= m.slashACStartIndex || value[m.slashACStartIndex] != '/' {
						// User deleted past the "/".
						m.closeSlashAC(false)
					} else {
						query := value[m.slashACStartIndex+1:]
						m.slashAC.SetQuery(query)
					}
					return tea.Batch(cmds...)
				}
			}
			// Handle completions if open.
			if m.completionsOpen {
				if msg, ok := m.completions.Update(msg); ok {
					switch msg := msg.(type) {
					case completions.SelectionMsg[completions.FileCompletionValue]:
						cmds = append(cmds, m.insertFileCompletion(msg.Value.Path))
						if !msg.KeepOpen {
							m.closeCompletions()
						}
					case completions.SelectionMsg[completions.ResourceCompletionValue]:
						cmds = append(cmds, m.insertMCPResourceCompletion(msg.Value))
						if !msg.KeepOpen {
							m.closeCompletions()
						}
					case completions.ClosedMsg:
						m.completionsOpen = false
					}
					return tea.Batch(cmds...)
				}
			}

			if ok := m.attachments.Update(msg); ok {
				return tea.Batch(cmds...)
			}
			if m.pendingBranch != nil && key.Matches(msg, m.keyMap.Editor.Escape) && !m.isRootBusy() {
				return m.beginBranchReturn(true)
			}

			switch {
			case key.Matches(msg, m.keyMap.Editor.AddImage):
				if cmd := m.openFilesDialog(); cmd != nil {
					cmds = append(cmds, cmd)
				}

			case key.Matches(msg, m.keyMap.Editor.PasteImage):
				if !m.currentModelSupportsImages() {
					cmds = append(cmds, util.ReportWarn(common.NoVisionWarning))
					break
				}
				cmds = append(cmds, m.pasteImageFromClipboard)

			case key.Matches(msg, m.keyMap.Editor.PasteText):
				cmds = append(cmds, m.pasteTextFromClipboard)

			case key.Matches(msg, m.keyMap.Editor.SendMessage):
				if m.branchNavigation != nil || m.branchRestoring {
					return nil
				}
				prevHeight := m.textarea.Height()
				value := m.textarea.Value()
				if before, ok := strings.CutSuffix(value, "\\"); ok {
					// If the last character is a backslash, remove it and add a newline.
					m.textarea.SetValue(before)
					if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
						cmds = append(cmds, cmd)
					}
					break
				}

				// Leave the text and attachments in place so they are
				// carried over in the draft.
				if m.reloading {
					cmds = append(cmds, util.ReportWarn(reloadInProgressMsg))
					return tea.Batch(cmds...)
				}

				// Otherwise, send the message
				m.textarea.Reset()
				if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
					cmds = append(cmds, cmd)
				}

				value = strings.TrimSpace(value)
				fileAttachments := m.attachments.List()
				skillAttachments := m.attachments.SkillList()

				// Block submit when there is no text and no text file
				// attachment. Skills alone are context — they need an
				// accompanying request. Don't reset attachments so the
				// user keeps their chips.
				if len(value) == 0 && !message.ContainsTextAttachment(fileAttachments) {
					if len(skillAttachments) > 0 {
						cmds = append(cmds, util.ReportInfo("Type a message to send with the attached skill(s)."))
					}
					return tea.Batch(cmds...)
				}

				input := agent.QueuedInput{Text: value, Attachments: fileAttachments, Skills: skillNames(skillAttachments)}
				// Sending the edited prompt ends the edit as part of the
				// send (sendInput), so its pause is decided once it has
				// queued or run. Anything else that empties the composer
				// ends it in syncQueue.
				input.EndsEdit = m.hasSession() && m.queue.Editing(m.session.ID)
				cmd, consumed := m.submitInput(input, skillAttachments)
				cmds = append(cmds, cmd)
				if !consumed {
					return tea.Batch(cmds...)
				}
				m.attachments.Reset()
				m.randomizePlaceholders()
				m.historyReset()
				cmds = append(cmds, m.loadPromptHistory())
				return tea.Batch(cmds...)
			case key.Matches(msg, m.keyMap.Chat.NewSession):
				if !m.hasSession() {
					break
				}
				if m.isRootBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
					break
				}
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Tab):
				if m.state != uiLanding {
					m.setState(m.state, uiFocusMain)
					m.textarea.Blur()
					m.activeChat().Focus()
					m.activeChat().SetSelected(m.activeChat().Len() - 1)
				}
			case key.Matches(msg, m.keyMap.Editor.OpenEditor):
				if m.isTargetBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is working, please wait..."))
					break
				}
				cmds = append(cmds, m.openEditor(m.textarea.Value()))
			case key.Matches(msg, m.keyMap.Editor.Newline):
				prevHeight := m.textarea.Height()
				m.textarea.InsertRune('\n')
				m.closeCompletions()
				cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
			case key.Matches(msg, m.keyMap.Editor.CopySelection) && m.textarea.HasSelection():
				cmds = append(cmds, m.copyEditorSelection(false))
			case key.Matches(msg, m.keyMap.Editor.CutSelection) && m.textarea.HasSelection():
				cmds = append(cmds, m.copyEditorSelection(true))
			case key.Matches(msg, m.keyMap.Editor.HistoryPrev):
				cmd := m.handleHistoryUp(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.HistoryNext):
				cmd := m.handleHistoryDown(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.Escape):
				cmd := m.handleHistoryEscape(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.Commands) && m.textarea.Value() == "" && !m.slashACOpen:
				// Open inline autocomplete instead of palette dialog.
				m.slashACOpen = true
				m.slashACStartIndex = 0
				m.slashACPositionStart = m.completionsPosition()
				m.slashAC.SetQuery("")
				m.slashAC.Show()
				// Let textarea.Update handle inserting the "/" character.
				prevHeight := m.textarea.Height()
				cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
			default:
				if handleGlobalKeys(msg) {
					// Handle global keys first before passing to textarea.
					break
				}

				// Check for @ trigger before passing to textarea.
				curValue := m.textarea.Value()
				curIdx := len(curValue)

				// Trigger completions on @.
				if msg.String() == "@" && !m.completionsOpen {
					// Only show if beginning of prompt or after whitespace.
					if curIdx == 0 || (curIdx > 0 && isWhitespace(curValue[curIdx-1])) {
						m.completionsOpen = true
						m.completionsQuery = ""
						m.completionsStartIndex = curIdx
						m.completionsPositionStart = m.completionsPosition()
						depth, limit := m.com.Config().Options.TUI.Completions.Limits()
						cmds = append(cmds, m.completions.Open(depth, limit, m.com.Workspace.MCPResources))
					}
				}

				// remove the details if they are open when user starts typing
				if m.detailsOpen {
					m.detailsOpen = false
					m.updateLayoutAndSize()
				}

				prevHeight := m.textarea.Height()
				cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))

				// Any text modification becomes the current draft.
				m.updateHistoryDraft(curValue)

				// After updating textarea, check if we need to filter completions.
				// Skip filtering on the initial @ keystroke since items are loading async.
				if m.completionsOpen && msg.String() != "@" {
					newValue := m.textarea.Value()
					newIdx := len(newValue)

					// Close completions if cursor moved before start.
					if newIdx <= m.completionsStartIndex {
						m.closeCompletions()
					} else if msg.String() == "space" {
						// Close on space.
						m.closeCompletions()
					} else {
						// Extract current word and filter.
						word := m.textareaWord()
						if strings.HasPrefix(word, "@") {
							m.completionsQuery = word[1:]
							m.completions.Filter(m.completionsQuery)
						} else if m.completionsOpen {
							m.closeCompletions()
						}
					}
				}
			}
		case uiFocusMain:
			switch {
			case key.Matches(msg, m.keyMap.Tab):
				// Do not focus the editor while drilled into a subagent.
				if m.isDrilledIn() {
					break
				}
				m.focus = uiFocusEditor
				m.sidebarScrollbarVisible = false
				cmds = append(cmds, m.textarea.Focus())
				m.activeChat().Blur()
			case m.isDrilledIn() && key.Matches(msg, m.keyMap.Chat.PillLeft):
				// Navigate back one drill-in level.
				m.drillStack = m.drillStack[:len(m.drillStack)-1]
				switch {
				case m.isDrilledIn():
					m.activeChat().Focus()
				case m.inChiefWindow():
					// The chief's editor is home, and typing into its chat
					// would run chat keys: B branches from a message.
					m.focus = uiFocusEditor
					cmds = append(cmds, m.textarea.Focus())
					m.chat.Blur()
				default:
					m.chat.Focus()
				}
				m.updateLayoutAndSize()
			case key.Matches(msg, m.keyMap.Chat.FocusSidebar):
				if m.state == uiChat && !m.isCompact && m.hasSession() && m.sidebarScrollable {
					m.focus = uiFocusSidebar
					m.activeChat().Blur()
				}
			case key.Matches(msg, m.keyMap.Chat.NewSession):
				if !m.hasSession() {
					break
				}
				if m.isRootBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
					break
				}
				m.focus = uiFocusEditor
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Chat.Branch):
				cmds = append(cmds, m.branchFromSelectedMessage())
			case key.Matches(msg, m.keyMap.Chat.Expand):
				m.activeChat().ToggleExpandedSelectedItem()
			case key.Matches(msg, m.keyMap.Chat.Up):
				m.activeChat().ScrollBy(-1)
				if !m.activeChat().SelectedItemInView() {
					m.activeChat().SelectPrev()
					m.activeChat().ScrollToSelected()
				}
			case key.Matches(msg, m.keyMap.Chat.Down):
				m.activeChat().ScrollBy(1)
				if !m.activeChat().SelectedItemInView() {
					m.activeChat().SelectNext()
					m.activeChat().ScrollToSelected()
				}
			case key.Matches(msg, m.keyMap.Chat.UpOneItem):
				m.activeChat().SelectPrev()
				m.activeChat().ScrollToSelected()
			case key.Matches(msg, m.keyMap.Chat.DownOneItem):
				m.activeChat().SelectNext()
				m.activeChat().ScrollToSelected()
			case key.Matches(msg, m.keyMap.Chat.HalfPageUp):
				m.activeChat().ScrollBy(-m.activeChat().Height() / 2)
				m.activeChat().SelectFirstInView()
			case key.Matches(msg, m.keyMap.Chat.HalfPageDown):
				m.activeChat().ScrollBy(m.activeChat().Height() / 2)
				m.activeChat().SelectLastInView()
			case key.Matches(msg, m.keyMap.Chat.PageUp):
				m.activeChat().ScrollBy(-m.activeChat().Height())
				m.activeChat().SelectFirstInView()
			case key.Matches(msg, m.keyMap.Chat.PageDown):
				m.activeChat().ScrollBy(m.activeChat().Height())
				m.activeChat().SelectLastInView()
			case key.Matches(msg, m.keyMap.Chat.Home):
				m.activeChat().ScrollToTop()
				m.activeChat().SelectFirst()
			case key.Matches(msg, m.keyMap.Chat.End):
				m.activeChat().ScrollToBottomAndSelectLast()
			default:
				if ok, cmd := m.activeChat().HandleKeyMsg(msg); ok {
					cmds = append(cmds, cmd)
				} else {
					handleGlobalKeys(msg)
				}
			}
		case uiFocusSidebar:
			if m.state != uiChat || m.isCompact || !m.hasSession() {
				break
			}
			switch {
			// The sidebar has no item selection, so plain and shifted arrows
			// both scroll it.
			case key.Matches(msg, m.keyMap.Chat.Up, m.keyMap.Chat.UpOneItem):
				m.sidebarOffset = max(0, m.sidebarOffset-4)
				m.sidebarScrollbarSeq++
			case key.Matches(msg, m.keyMap.Chat.Down, m.keyMap.Chat.DownOneItem):
				maxOffset := m.sidebarMaxOffsetVal
				if m.sidebarOffset < maxOffset {
					m.sidebarOffset = min(m.sidebarOffset+4, maxOffset)
					m.sidebarScrollbarSeq++
				}
			case key.Matches(msg, m.keyMap.Chat.Home):
				m.sidebarOffset = 0
				m.sidebarScrollbarSeq++
			case key.Matches(msg, m.keyMap.Chat.End):
				m.sidebarOffset = m.sidebarMaxOffsetVal
				m.sidebarScrollbarSeq++
			case key.Matches(msg, m.keyMap.Chat.FocusChat):
				m.focus = uiFocusMain
				m.sidebarScrollbarVisible = false
				m.activeChat().Focus()
			case key.Matches(msg, m.keyMap.Tab):
				m.focus = uiFocusEditor
				m.sidebarScrollbarVisible = false
				cmds = append(cmds, m.textarea.Focus())
				m.activeChat().Blur()
			default:
				handleGlobalKeys(msg)
			}
		default:
			handleGlobalKeys(msg)
		}
	default:
		handleGlobalKeys(msg)
	}

	return tea.Sequence(cmds...)
}

// renderBreadcrumb renders the drill-in breadcrumb bar (e.g. "Main > Explorer:
// Search auth") for the given display width. Returns an empty string when not
// drilled in.
func (m *UI) renderBreadcrumb(width int) string {
	if !m.isDrilledIn() {
		return ""
	}
	t := m.com.Styles
	root, sep := chiefBreadcrumb(m.inChiefWindow())
	sep = t.Breadcrumb.Sep.Render(sep)
	parts := []string{t.Breadcrumb.Root.Render(root)}
	for _, entry := range m.drillStack {
		parts = append(parts, t.Breadcrumb.Label.Render(entry.label))
	}
	full := " " + strings.Join(parts, sep)
	if ansi.StringWidth(full) > width {
		full = ansi.Truncate(full, width-1, "…")
	}
	return full
}

// drawHeader draws the header section of the UI.
func (m *UI) drawHeader(scr uv.Screen, area uv.Rectangle) {
	// Use the viewed session's stats when drilled in so the context
	// percentage reflects the subagent, not the root session.
	sess := m.viewedSession()
	m.header.drawHeader(
		scr,
		area,
		sess,
		m.isCompact,
		m.detailsOpen,
		area.Dx(),
		m.features.headerChips(),
	)
}

// Draw implements [uv.Drawable] and draws the UI model.
func (m *UI) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	layout := m.generateLayout(area.Dx(), area.Dy())

	if m.layout != layout {
		m.layout = layout
		m.updateSize()
	} else if m.state == uiChat && m.hasSession() {
		// Re-render pills on every draw so the box appears even when
		// the layout footprint hasn't changed (e.g. todos arrived
		// while the panel was collapsed). updateSize already calls
		// renderPills, but only when the layout actually differs;
		// this catches the steady-state case.
		m.renderPills()
	}

	if m.state == uiChat && m.hasSession() && !m.isCompact {
		m.updateSidebarScrollState()
	}

	// Clear the screen first
	screen.Clear(scr)

	switch m.state {
	case uiOnboarding:
		m.drawHeader(scr, layout.header)

		// NOTE: Onboarding flow will be rendered as dialogs below, but
		// positioned at the bottom left of the screen.

	case uiLanding:
		m.drawHeader(scr, layout.header)
		main := uv.NewStyledString(m.landingView())
		main.Draw(scr, layout.main)

		editor := uv.NewStyledString(m.renderEditorView(scr.Bounds().Dx()))
		editor.Draw(scr, layout.editor)

	case uiChat:
		if m.isCompact {
			m.drawHeader(scr, layout.header)
		} else {
			m.drawSidebar(scr, layout.sidebar)
		}

		if m.isDrilledIn() {
			// Render the breadcrumb bar at the top of the main area.
			// renderBreadcrumb truncates to a single line, so the bar
			// occupies exactly drillInChatTopMargin-1 rows plus a
			// one-line margin — the same offset activeChatArea uses for
			// mouse-coordinate translation.
			breadcrumb := m.renderBreadcrumb(layout.main.Dx())
			bcArea := image.Rect(
				layout.main.Min.X, layout.main.Min.Y,
				layout.main.Max.X, layout.main.Min.Y+drillInChatTopMargin-1,
			)
			uv.NewStyledString(breadcrumb).Draw(scr, bcArea)

			chatArea := m.activeChatArea()
			m.activeChat().Draw(scr, chatArea)
			if footer := m.features.drillInFooter(); footer != nil {
				footerArea := image.Rect(layout.main.Min.X, chatArea.Max.Y, layout.main.Max.X, layout.main.Max.Y)
				uv.NewStyledString(footer.Render(footerArea.Dx())).Draw(scr, footerArea)
			}
		} else {
			m.activeChat().Draw(scr, layout.main)
		}
		// The pills area has no height, and nothing to draw, where the
		// editor is hidden.
		uv.NewStyledString(m.pillsView).Draw(scr, layout.pills)
		// The editor is there for the root session, and hidden in a
		// drill-in.
		if !m.isDrilledIn() {
			editorWidth := scr.Bounds().Dx()
			if !m.isCompact {
				editorWidth -= layout.sidebar.Dx()
			}
			editor := uv.NewStyledString(m.renderEditorView(editorWidth))
			editor.Draw(scr, layout.editor)
		}

		// Draw details overlay in compact mode when open
		if m.isCompact && m.detailsOpen {
			m.drawSessionDetails(scr, layout.sessionDetails)
		}
	}

	isOnboarding := m.state == uiOnboarding

	// Add status and help layer
	m.status.SetHideHelp(isOnboarding)
	m.status.Draw(scr, layout.status)

	// Draw completions popup if open
	if !isOnboarding && m.completionsOpen && m.completions.HasItems() {
		w, h := m.completions.Size()
		x := m.completionsPositionStart.X
		y := m.completionsPositionStart.Y - h

		screenW := area.Dx()
		if x+w > screenW {
			x = screenW - w
		}
		x = max(0, x)
		y = max(0, y+1) // Offset for attachments row

		completionsView := uv.NewStyledString(m.completions.Render())
		completionsView.Draw(scr, image.Rectangle{
			Min: image.Pt(x, y),
			Max: image.Pt(x+w, y+h),
		})
	}

	// Draw slash autocomplete popup if open, positioned like the @
	// completions dropdown — left edge aligned with the "/" cursor.
	if !isOnboarding && m.slashACOpen && m.slashAC.Len() > 0 {
		w := min(80, m.layout.editor.Dx())
		h := m.slashAC.ViewHeight()
		x := m.slashACPositionStart.X
		y := m.slashACPositionStart.Y - h
		screenW := area.Dx()
		if x+w > screenW {
			x = screenW - w
		}
		x = max(0, x)
		y = max(0, y+1) // Offset for attachments row.

		acView := uv.NewStyledString(m.slashAC.Render(w))
		acView.Draw(scr, image.Rectangle{
			Min: image.Pt(x, y),
			Max: image.Pt(x+w, y+h),
		})
	}

	// Debugging rendering (visually see when the tui rerenders)
	if os.Getenv("ANVIL_UI_DEBUG") == "true" {
		debugView := lipgloss.NewStyle().Background(lipgloss.ANSIColor(rand.Intn(256))).Width(4).Height(2)
		debug := uv.NewStyledString(debugView.String())
		debug.Draw(scr, image.Rectangle{
			Min: image.Pt(4, 1),
			Max: image.Pt(8, 3),
		})
	}

	// This needs to come last to overlay on top of everything. We always pass
	// the full screen bounds because the dialogs will position themselves
	// accordingly.
	if m.dialog.HasDialogs() {
		return m.dialog.Draw(scr, scr.Bounds())
	}

	switch m.focus {
	case uiFocusEditor:
		if m.layout.editor.Dy() <= 0 {
			// Don't show cursor if editor is not visible
			return nil
		}
		if m.detailsOpen && m.isCompact {
			// Don't show cursor if details overlay is open
			return nil
		}

		if m.textarea.Focused() {
			cur := m.textarea.Cursor()

			cur.Y += m.layout.editor.Min.Y + editorAttachmentsRow
			return cur
		}
	}
	return nil
}

// toggleMouseSupport flips mouse capture and saves options.tui.mouse. It
// runs synchronously, like the notifications toggle, and only flips the UI
// once the setting is saved, so the palette label (read from config) never
// disagrees with the live mouse mode.
func (m *UI) toggleMouseSupport() tea.Cmd {
	newValue := !m.mouseEnabled
	if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.mouse", newValue); err != nil {
		return util.ReportError(err)
	}
	m.mouseEnabled = newValue
	// A drag in progress can never see its release once capture is off.
	m.textareaMouseSelecting = false
	status := "disabled"
	if newValue {
		status = "enabled"
	}
	return util.CmdHandler(util.NewInfoMsg("Mouse support " + status))
}

// mouseEnabledByConfig reports whether options.tui.mouse leaves mouse
// capture on. It defaults to on.
func mouseEnabledByConfig(opts *config.Options) bool {
	return opts == nil || opts.TUI == nil || opts.TUI.Mouse == nil || *opts.TUI.Mouse
}

// mouseMode is the mouse reporting mode for the view.
func mouseMode(enabled bool) tea.MouseMode {
	if !enabled {
		return tea.MouseModeNone
	}
	return tea.MouseModeCellMotion
}

// View renders the UI model's view.
func (m *UI) View() tea.View {
	var v tea.View
	v.AltScreen = true
	if !m.isTransparent {
		v.BackgroundColor = m.com.Styles.Background
	}
	v.MouseMode = mouseMode(m.mouseEnabled)
	v.ReportFocus = m.caps.ReportFocusEvents
	var sessionTitle string
	if m.hasSession() {
		sessionTitle = headerSessionTitle(m.session)
	}
	v.WindowTitle = windowTitle(sessionTitle, m.com.Workspace.WorkingDir())

	if m.canvas.RenderBuffer == nil || m.canvas.Bounds().Dx() != m.width || m.canvas.Bounds().Dy() != m.height {
		m.canvas = uv.NewScreenBuffer(m.width, m.height)
	}
	v.Cursor = m.Draw(m.canvas, m.canvas.Bounds())

	content := trimTrailingSpaces(m.canvas.Render())

	v.Content = content
	if m.progressBarEnabled && m.sendProgressBar && m.isAgentBusy() {
		// HACK: use a random percentage to prevent ghostty from hiding it
		// after a timeout.
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarIndeterminate, rand.Intn(100))
	}

	return v
}

// trimTrailingSpaces normalises \r\n line endings to \n and strips trailing
// space characters from every line in a single pass. It is equivalent to the
// four-step pipeline: strings.ReplaceAll + Split + per-line TrimRight + Join,
// but allocates only one strings.Builder instead of two intermediate slices.
func trimTrailingSpaces(s string) string {
	b := strings.Builder{}
	b.Grow(len(s))

	lineStart := 0
	lastNonSpace := -1

	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\r' && i+1 < len(s) && s[i+1] == '\n':
			// Normalise \r\n → \n and strip trailing spaces on this line.
			if lastNonSpace >= lineStart {
				b.WriteString(s[lineStart : lastNonSpace+1])
			}
			b.WriteByte('\n')
			i++ // consume the '\n' as well
			lineStart = i + 1
			lastNonSpace = -1
		case c == '\n':
			if lastNonSpace >= lineStart {
				b.WriteString(s[lineStart : lastNonSpace+1])
			}
			b.WriteByte('\n')
			lineStart = i + 1
			lastNonSpace = -1
		case c != ' ':
			lastNonSpace = i
		}
	}

	// Flush the last line (which may have no trailing newline).
	if lineStart < len(s) && lastNonSpace >= lineStart {
		b.WriteString(s[lineStart : lastNonSpace+1])
	}

	return b.String()
}

// ShortHelp implements [help.KeyMap].
func (m *UI) ShortHelp() []key.Binding {
	var binds []key.Binding
	k := &m.keyMap
	tab := k.Tab
	commands := k.Commands
	if m.focus == uiFocusEditor && m.textarea.Value() == "" {
		commands.SetHelp("/ or ctrl+p", "commands")
	}

	switch m.state {
	case uiChat:
		// Show the cancel binding when Esc would cancel something.
		if m.isBusy(m.cancelTargetID()) {
			cancelBinding := k.Chat.Cancel
			if m.isCanceling {
				cancelBinding.SetHelp("esc", "press again to cancel")
			}
			binds = append(binds, cancelBinding)
		}

		switch m.focus {
		case uiFocusEditor:
			tab.SetHelp("tab", "focus chat")
		default:
			tab.SetHelp("tab", "focus editor")
		}

		binds = append(
			binds,
			tab,
			commands,
			k.Models,
		)

		if m.canToggleSidebar() {
			binds = append(binds, k.Chat.ToggleSidebar)
		}

		switch m.focus {
		case uiFocusEditor:
			binds = append(
				binds,
				k.Editor.Newline,
			)
		case uiFocusSidebar:
			// Plain arrows also scroll the sidebar; show them instead of
			// the shifted chat-scroll binding.
			sidebarScroll := k.Chat.UpDown
			sidebarScroll.SetHelp("↑↓", "scroll")
			binds = append(
				binds,
				sidebarScroll,
				k.Chat.FocusChat,
			)
		case uiFocusMain:
			binds = append(binds, m.selectedItemBindings()...)
			if _, ok := m.activeChat().SelectedItem().(*chat.TurnSummaryItem); ok {
				binds = append(binds, k.Chat.ToggleAllFolds)
			}
			binds = append(
				binds,
				k.Chat.UpDown,
				k.Chat.UpDownOneItem,
				k.Chat.PageUp,
				k.Chat.PageDown,
				k.Chat.Copy,
			)
			if m.pillsExpanded && len(m.pillSections()) > 1 {
				binds = append(binds, k.Chat.PillLeft)
			}
		}
	default:
		// TODO: other states
		// if m.session == nil {
		// no session selected
		binds = append(
			binds,
			commands,
			k.Models,
			k.Editor.Newline,
		)
	}

	binds = append(
		binds,
		m.quitBinding(),
		k.Help,
	)

	if m.pendingBranch != nil && m.focus == uiFocusEditor && !m.isRootBusy() {
		binds = append(binds, key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "return to previous branch")))
	}
	return binds
}

// selectedItemBindings are the help entries for keys only the selected chat
// item handles.
func (m *UI) selectedItemBindings() []key.Binding {
	selected := m.activeChat().SelectedItem()
	if diagram, ok := selected.(*chat.DiagramItem); ok && !diagram.Failed() {
		return []key.Binding{m.keyMap.Chat.OpenDiagram, m.keyMap.Chat.CopyImage}
	}
	if _, ok := selected.(*chat.TurnSummaryItem); ok {
		return []key.Binding{m.keyMap.Chat.Expand}
	}
	var binds []key.Binding
	image := chat.ShowsToolImage(selected)
	if image {
		binds = append(binds, m.keyMap.Chat.OpenImage, m.keyMap.Chat.CopyImage)
	}
	open, file := chat.FileKeys(selected)
	switch {
	case image:
		// The image item already listed OpenImage.
	case open == chat.OpensImage:
		binds = append(binds, m.keyMap.Chat.OpenImage)
	case open == chat.OpensFile:
		binds = append(binds, m.keyMap.Chat.OpenFile)
	}
	if file {
		binds = append(binds, m.keyMap.Chat.EditFile, m.keyMap.Chat.RevealFile)
	}
	return binds
}

// FullHelp implements [help.KeyMap].
func (m *UI) FullHelp() [][]key.Binding {
	var binds [][]key.Binding
	k := &m.keyMap
	help := k.Help
	help.SetHelp("ctrl+g", "less")
	hasAttachments := m.attachments.HasContent()
	hasSession := m.hasSession()
	commands := k.Commands
	if m.focus == uiFocusEditor && m.textarea.Value() == "" {
		commands.SetHelp("/ or ctrl+p", "commands")
	}

	switch m.state {
	case uiChat:
		// Show the cancel binding when Esc would cancel something.
		if m.isBusy(m.cancelTargetID()) {
			cancelBinding := k.Chat.Cancel
			if m.isCanceling {
				cancelBinding.SetHelp("esc", "press again to cancel")
			}
			binds = append(binds, []key.Binding{cancelBinding})
		}

		mainBinds := []key.Binding{}
		tab := k.Tab
		switch m.focus {
		case uiFocusEditor:
			tab.SetHelp("tab", "focus chat")
		default:
			tab.SetHelp("tab", "focus editor")
		}

		mainBinds = append(
			mainBinds,
			tab,
			commands,
			k.Models,
			k.Sessions,
			k.ToggleYolo,
		)
		if m.com.Workspace.PermissionBouncerConfigured() {
			mainBinds = append(mainBinds, k.CycleBouncer)
		}
		if hasSession {
			mainBinds = append(mainBinds, k.Chat.NewSession, k.Chat.EndFollow)
		}
		mainBinds = append(mainBinds, m.features.helpBindings()...)
		if m.canToggleSidebar() {
			mainBinds = append(mainBinds, k.Chat.ToggleSidebar)
		}

		binds = append(binds, mainBinds)

		switch m.focus {
		case uiFocusEditor:
			editorBinds := []key.Binding{
				k.Editor.Newline,
				k.Editor.MentionFile,
				k.Editor.OpenEditor,
				k.Editor.PasteText,
				k.Editor.SelectAll,
				k.Editor.CopySelection,
				k.Editor.CutSelection,
			}
			if m.currentModelSupportsImages() {
				editorBinds = append(editorBinds, k.Editor.AddImage, k.Editor.PasteImage)
			}
			binds = append(binds, editorBinds)
			if hasAttachments {
				binds = append(
					binds,
					[]key.Binding{
						k.Editor.AttachmentDeleteMode,
						k.Editor.DeleteAllAttachments,
						k.Editor.Escape,
					},
				)
			}
		case uiFocusSidebar:
			// Plain arrows also scroll the sidebar; show them instead of
			// the shifted chat-scroll binding.
			sidebarScroll := k.Chat.UpDown
			sidebarScroll.SetHelp("↑↓", "scroll")
			binds = append(
				binds,
				[]key.Binding{
					sidebarScroll,
				},
				[]key.Binding{
					k.Chat.FocusChat,
				},
				[]key.Binding{
					k.Chat.Home,
					k.Chat.End,
				},
			)
		case uiFocusMain:
			binds = append(
				binds,
				[]key.Binding{
					k.Chat.UpDown,
					k.Chat.UpDownOneItem,
					k.Chat.PageUp,
					k.Chat.PageDown,
				},
				[]key.Binding{
					k.Chat.HalfPageUp,
					k.Chat.HalfPageDown,
					k.Chat.Home,
					k.Chat.End,
					k.Chat.FocusSidebar,
				},
				append([]key.Binding{
					k.Chat.Copy,
					k.Chat.ClearHighlight,
				}, m.selectedItemBindings()...),
			)
			if m.pillsExpanded && len(m.pillSections()) > 1 {
				binds = append(binds, []key.Binding{k.Chat.PillLeft})
			}
		}
	default:
		if m.session == nil {
			// no session selected
			binds = append(
				binds,
				[]key.Binding{
					commands,
					k.Models,
					k.Sessions,
					k.ToggleYolo,
				},
			)
			if m.com.Workspace.PermissionBouncerConfigured() {
				binds[len(binds)-1] = append(binds[len(binds)-1], k.CycleBouncer)
			}
			editorBinds := []key.Binding{
				k.Editor.Newline,
				k.Editor.MentionFile,
				k.Editor.OpenEditor,
				k.Editor.PasteText,
				k.Editor.SelectAll,
				k.Editor.CopySelection,
				k.Editor.CutSelection,
			}
			if m.currentModelSupportsImages() {
				editorBinds = append(editorBinds, k.Editor.AddImage, k.Editor.PasteImage)
			}
			binds = append(binds, editorBinds)
			if hasAttachments {
				binds = append(
					binds,
					[]key.Binding{
						k.Editor.AttachmentDeleteMode,
						k.Editor.DeleteAllAttachments,
						k.Editor.Escape,
					},
				)
			}
		}
	}

	binds = append(
		binds,
		[]key.Binding{
			help,
			m.quitBinding(),
		},
	)

	if m.pendingBranch != nil && m.focus == uiFocusEditor && !m.isRootBusy() {
		binds = append(binds, []key.Binding{key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "return to previous branch"))})
	}
	if m.focus == uiFocusMain && hasSession && m.session.Conversational() && !m.isDrilledIn() {
		binds = append(binds, []key.Binding{k.Chat.Branch})
	}
	if m.inChiefWindow() {
		binds = m.withoutChiefRefusedKeys(binds)
	}
	return binds
}

// quitBinding returns the Quit key binding with context-aware help text.
func (m *UI) quitBinding() key.Binding {
	quit := m.keyMap.Quit
	if m.state == uiChat || m.state == uiLanding {
		switch {
		case m.textarea.Value() != "" || m.attachments.HasContent():
			quit.SetHelp("ctrl+c", "clear")
		case m.isBusy(m.cancelTargetID()):
			quit.SetHelp("ctrl+c", "cancel")
		}
	}
	return quit
}

func (m *UI) currentModelSupportsImages() bool {
	cfg := m.com.Config()
	if cfg == nil {
		return false
	}
	model := cfg.GetModelByType(config.SelectedModelTypeLarge)
	return model != nil && model.SupportsImages
}

// toggleCompactMode toggles compact mode between uiChat and uiChatCompact states.
func (m *UI) toggleCompactMode() tea.Cmd {
	m.forceCompactMode = !m.forceCompactMode

	err := m.com.Workspace.SetCompactMode(config.ScopeGlobal, m.forceCompactMode)
	if err != nil {
		return util.ReportError(err)
	}

	var cmds []tea.Cmd
	if m.forceCompactMode && m.focus == uiFocusSidebar {
		// The sidebar is going away, so focus the editor again to keep key
		// events routed somewhere useful.
		m.sidebarScrollbarVisible = false
		m.focus = uiFocusEditor
		cmds = append(cmds, m.textarea.Focus())
	}

	m.updateLayoutAndSize()

	return tea.Batch(cmds...)
}

// canToggleSidebar reports whether the sidebar can be shown right now, i.e.
// a chat session is active and the terminal is large enough for the full
// layout.
func (m *UI) canToggleSidebar() bool {
	return m.state == uiChat && m.hasSession() &&
		m.width >= compactModeWidthBreakpoint &&
		m.height >= compactModeHeightBreakpoint
}

// updateLayoutAndSize updates the layout and sizes of UI components.
func (m *UI) updateLayoutAndSize() {
	// Determine if we should be in compact mode
	if m.state == uiChat {
		if m.forceCompactMode {
			m.isCompact = true
		} else if m.width < compactModeWidthBreakpoint || m.height < compactModeHeightBreakpoint {
			m.isCompact = true
		} else {
			m.isCompact = false
		}
	}

	// First pass sizes components from the current textarea height.
	m.layout = m.generateLayout(m.width, m.height)
	prevHeight := m.textarea.Height()
	m.updateSize()

	// SetWidth can change textarea height due to soft-wrap recalculation.
	// If that happens, run one reconciliation pass with the new height.
	if m.textarea.Height() != prevHeight {
		m.layout = m.generateLayout(m.width, m.height)
		m.updateSize()
	}
}

// handleTextareaHeightChange checks whether the textarea height changed and,
// if so, recalculates the layout. When the chat is in follow mode it keeps
// the view scrolled to the bottom. The returned command, if non-nil, must be
// batched by the caller.
func (m *UI) handleTextareaHeightChange(prevHeight int) tea.Cmd {
	if m.textarea.Height() == prevHeight {
		return nil
	}
	m.updateLayoutAndSize()
	if m.state == uiChat && m.activeChat().Follow() {
		m.activeChat().ScrollToBottom()
	}
	return nil
}

// updateTextarea updates the textarea for msg and then reconciles layout if
// the textarea height changed as a result.
func (m *UI) updateTextarea(msg tea.Msg) tea.Cmd {
	return m.updateTextareaWithPrevHeight(msg, m.textarea.Height())
}

// updateTextareaWithPrevHeight is for cases when the height of the layout may
// have changed.
//
// Particularly, it's for cases where the textarea changes before
// textarea.Update is called (for example, SetValue, Reset, and InsertRune). We
// pass the height from before those changes took place so we can compare
// "before" vs "after" sizing and recalculate the layout if the textarea grew
// or shrank.
func (m *UI) updateTextareaWithPrevHeight(msg tea.Msg, prevHeight int) tea.Cmd {
	ta, cmd := m.textarea.Update(msg)
	m.textarea = ta
	return tea.Batch(cmd, m.handleTextareaHeightChange(prevHeight))
}

// updateSize updates the sizes of UI components based on the current layout.
func (m *UI) updateSize() {
	m.features.layoutFooter()
	// Set status width
	m.status.SetWidth(m.layout.status.Dx())

	chatWidth := m.layout.main.Dx()
	chatHeight := m.layout.main.Dy()
	// Root chat always gets the full main area height.
	m.chat.SetSize(chatWidth, chatHeight)
	// Drill-in chats: the active one loses the breadcrumb rows.
	for i, entry := range m.drillStack {
		h := chatHeight
		if i == len(m.drillStack)-1 {
			h = max(0, chatHeight-drillInChatTopMargin-m.features.drillInFooterLines())
		}
		entry.chat.SetSize(chatWidth, h)
	}

	m.textarea.MaxHeight = TextareaMaxHeight
	m.textarea.SetWidth(m.layout.editor.Dx())
	m.renderPills()

	// Handle different app states
	switch m.state {
	case uiChat:
		if !m.isCompact {
			m.cacheSidebarLogo(m.layout.sidebar.Dx())
		}
	}
}

// generateLayout calculates the layout rectangles for all UI components based
// on the current UI state and terminal dimensions.
func (m *UI) generateLayout(w, h int) uiLayout {
	// The screen area we're working with
	area := image.Rect(0, 0, w, h)

	// The help height
	helpHeight := 1
	// The editor height: textarea height + margin for attachments and bottom spacing.
	// When drilled into a subagent, the editor is hidden (height = 0) so the
	// main area can use all available vertical space.
	editorHeight := m.textarea.Height() + editorHeightMargin
	if m.isDrilledIn() {
		editorHeight = 0
	}
	// The sidebar width
	sidebarWidth := 32
	// The header height
	const landingHeaderHeight = 4

	var helpKeyMap help.KeyMap = m
	if m.status != nil && m.status.ShowingAll() {
		for _, row := range helpKeyMap.FullHelp() {
			helpHeight = max(helpHeight, len(row))
		}
	}

	var appRect, helpRect image.Rectangle
	layout.Vertical(
		layout.Len(area.Dy()-helpHeight),
		layout.Fill(1),
	).Split(area).Assign(&appRect, &helpRect)

	uiLayout := uiLayout{
		area:   area,
		status: helpRect,
	}

	// Handle different app states
	switch m.state {
	case uiOnboarding:
		// Layout
		//
		// header
		// ------
		// main
		// ------
		// help

		var headerRect, mainRect image.Rectangle
		layout.Vertical(
			layout.Len(landingHeaderHeight),
			layout.Fill(1),
		).Split(appRect).Assign(&headerRect, &mainRect)
		uiLayout.header = headerRect
		uiLayout.main = mainRect

	case uiLanding:
		// Layout
		//
		// header
		// ------
		// main
		// ------
		// editor
		// ------
		// help
		var headerRect, mainRect image.Rectangle
		layout.Vertical(
			layout.Len(landingHeaderHeight),
			layout.Fill(1),
		).Split(appRect).Assign(&headerRect, &mainRect)
		var editorRect image.Rectangle
		layout.Vertical(
			layout.Len(mainRect.Dy()-editorHeight),
			layout.Fill(1),
		).Split(mainRect).Assign(&mainRect, &editorRect)
		uiLayout.header = headerRect
		uiLayout.main = mainRect
		uiLayout.editor = editorRect

	case uiChat:
		if m.isCompact {
			// Layout
			//
			// compact-header
			// ------
			// main
			// ------
			// editor
			// ------
			// help
			const compactHeaderHeight = 1
			var headerRect, mainRect image.Rectangle
			layout.Vertical(
				layout.Len(compactHeaderHeight),
				layout.Fill(1),
			).Split(appRect).Assign(&headerRect, &mainRect)
			detailsHeight := min(sessionDetailsMaxHeight, area.Dy()-1) // One row for the header
			var sessionDetailsArea image.Rectangle
			layout.Vertical(
				layout.Len(detailsHeight),
				layout.Fill(1),
			).Split(appRect).Assign(&sessionDetailsArea, new(image.Rectangle))
			uiLayout.sessionDetails = sessionDetailsArea
			uiLayout.sessionDetails.Min.Y += compactHeaderHeight // adjust for header
			// Add one line gap between header and main content, unless the
			// breadcrumb is present — it visually connects to the header.
			if !m.isDrilledIn() {
				mainRect.Min.Y += 1
			}
			var editorRect image.Rectangle
			layout.Vertical(
				layout.Len(mainRect.Dy()-editorHeight),
				layout.Fill(1),
			).Split(mainRect).Assign(&mainRect, &editorRect)
			mainRect.Max.X -= 1 // Add padding right
			uiLayout.header = headerRect
			pillsHeight := m.pillsAreaHeight()
			if pillsHeight > 0 {
				pillsHeight = min(pillsHeight, mainRect.Dy())
				var chatRect, pillsRect image.Rectangle
				layout.Vertical(
					layout.Len(mainRect.Dy()-pillsHeight),
					layout.Fill(1),
				).Split(mainRect).Assign(&chatRect, &pillsRect)
				uiLayout.main = chatRect
				uiLayout.pills = pillsRect
			} else {
				uiLayout.main = mainRect
			}
			// Add bottom margin to main
			uiLayout.main.Max.Y -= 1
			uiLayout.editor = editorRect
		} else {
			// Layout
			//
			// ------|---
			// main  |
			// ------| side
			// editor|
			// ----------
			// help

			var mainRect, sideRect image.Rectangle
			layout.Horizontal(
				layout.Len(appRect.Dx()-sidebarWidth),
				layout.Fill(1),
			).Split(appRect).Assign(&mainRect, &sideRect)
			// Add padding left
			sideRect.Min.X += 1
			var editorRect image.Rectangle
			layout.Vertical(
				layout.Len(mainRect.Dy()-editorHeight),
				layout.Fill(1),
			).Split(mainRect).Assign(&mainRect, &editorRect)
			mainRect.Max.X -= 1 // Add padding right
			uiLayout.sidebar = sideRect
			pillsHeight := m.pillsAreaHeight()
			if pillsHeight > 0 {
				pillsHeight = min(pillsHeight, mainRect.Dy())
				var chatRect, pillsRect image.Rectangle
				layout.Vertical(
					layout.Len(mainRect.Dy()-pillsHeight),
					layout.Fill(1),
				).Split(mainRect).Assign(&chatRect, &pillsRect)
				uiLayout.main = chatRect
				uiLayout.pills = pillsRect
			} else {
				uiLayout.main = mainRect
			}
			// Add bottom margin to main
			uiLayout.main.Max.Y -= 1
			uiLayout.editor = editorRect
		}
	}

	return uiLayout
}

// uiLayout defines the positioning of UI elements.
type uiLayout struct {
	// area is the overall available area.
	area uv.Rectangle

	// header is the header shown in special cases
	// e.x when the sidebar is collapsed
	// or when in the landing page
	// or in init/config
	header uv.Rectangle

	// main is the area for the main pane. (e.x chat, configure, landing)
	main uv.Rectangle

	// pills is the area for the pills panel.
	pills uv.Rectangle

	// editor is the area for the editor pane.
	editor uv.Rectangle

	// sidebar is the area for the sidebar.
	sidebar uv.Rectangle

	// status is the area for the status view.
	status uv.Rectangle

	// session details is the area for the session details overlay in compact mode.
	sessionDetails uv.Rectangle
}

func (m *UI) openEditor(value string) tea.Cmd {
	tmpfile, err := os.CreateTemp("", "msg_*.md")
	if err != nil {
		return util.ReportError(err)
	}
	tmpPath := tmpfile.Name()
	defer tmpfile.Close() //nolint:errcheck
	if _, err := tmpfile.WriteString(value); err != nil {
		return util.ReportError(err)
	}
	cmd, err := editor.Command(
		"anvil",
		tmpPath,
		editor.AtPosition(
			m.textarea.Line()+1,
			m.textarea.Column()+1,
		),
	)
	if err != nil {
		return util.ReportError(err)
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		defer func() {
			_ = os.Remove(tmpPath)
		}()

		if err != nil {
			return util.ReportError(err)
		}
		return editorFileMsg(tmpPath)
	})
}

// editorFileMsg reads the file the external editor was supposed to write and
// turns it into the message that replaces the composer text. An emptied buffer
// yields an empty Text, which clears the composer just like deleting every
// character in-app does.
func editorFileMsg(path string) tea.Msg {
	content, err := os.ReadFile(path)
	if err != nil {
		return util.ReportError(err)
	}
	return openEditorMsg{
		Text: strings.TrimSpace(string(content)),
	}
}

// closeCompletions closes the completions popup and resets state.
func (m *UI) closeCompletions() {
	m.completionsOpen = false
	m.completionsQuery = ""
	m.completionsStartIndex = 0
	m.completions.Close()
}

// buildSlashACItems builds the unified autocomplete item list from
// custom commands and active skills.
func (m *UI) buildSlashACItems() []autocomplete.Item {
	var items []autocomplete.Item

	// Builtin slash commands are added first so they take precedence
	// over user-defined commands and skills with the same name.
	for _, b := range m.builtinCommands() {
		if m.inChiefWindow() && slices.Contains(chiefRefusedBuiltins, b.name) {
			continue
		}
		items = append(items, autocomplete.Item{
			Name:        b.name,
			DisplayName: b.name,
			Description: b.desc,
			Type:        autocomplete.BuiltinItem,
			ID:          "builtin:" + b.name,
		})
	}

	for _, cmd := range m.customCommands {
		displayName := cmd.SlashName()
		items = append(items, autocomplete.Item{
			Name:         displayName,
			DisplayName:  displayName,
			Description:  cmd.DisplayDescription(),
			ArgumentHint: cmd.ArgumentHint,
			Type:         autocomplete.CommandItem,
			ID:           "cmd:" + cmd.ID,
		})
	}
	for _, ss := range m.skillStates {
		if ss.State != skills.StateNormal {
			continue
		}
		desc := ""
		unlisted := false
		if skill := m.activeSkills[ss.Name]; skill != nil {
			desc = skill.Description
			unlisted = skill.Unlisted
		}
		items = append(items, autocomplete.Item{
			Name:        ss.Name,
			Description: desc,
			Type:        autocomplete.SkillItem,
			Unlisted:    unlisted,
			ID:          "skill:" + ss.Name,
		})
	}
	return items
}

// tryExecuteSlashCommand checks if value starts with "/" followed by a known
// command name. If matched, it executes the command (with argument
// substitution and skill preloading) and returns a tea.Cmd. Returns nil if
// the value is not a slash command.
func (m *UI) tryExecuteSlashCommand(value string) tea.Cmd {
	return m.executeSlashCommand(value, m.attachments.SkillList(), false)
}

// executeSlashCommand is tryExecuteSlashCommand with the skill chips sent
// alongside value; endsEdit marks a custom command's prompt as the send
// of an edited queued prompt.
func (m *UI) executeSlashCommand(value string, chips []attachments.SkillAttachment, endsEdit bool) tea.Cmd {
	if !strings.HasPrefix(value, "/") {
		return nil
	}
	// Builtin slash commands are checked before user-defined commands.
	// If a user has a custom command with the same name as a builtin,
	// the builtin wins.
	if cmd := m.tryExecuteBuiltinCommand(value); cmd != nil {
		return cmd
	}

	cmd, ok := commands.MatchSlash(m.customCommands, value)
	if !ok {
		return nil
	}
	argName := cmd.SlashName()
	rawArgs := extractSlashArgs(value, argName)

	if len(cmd.Problems) > 0 {
		// Put the line back, so it can be fixed or cleared.
		m.setEditorText(value)
		return refuseBrokenCommand(argName, cmd.Problems)
	}

	if m.chiefStartsLead(cmd) {
		if refusal := chiefCommandRefusal(cmd, rawArgs); refusal != "" {
			if !cmd.UserOnly {
				m.setEditorText(value)
			}
			return util.ReportInfo(refusal)
		}
		names := skillNames(chips)
		return m.sendInput(commands.FormatCommandRequestXML(argName, names, rawArgs), agent.QueuedInput{Text: value, Skills: names, EndsEdit: endsEdit})
	}

	// Named arguments can only be filled in the arguments dialog, so open
	// it here rather than returning the action as a message: with no
	// dialog open, Update has nowhere to route that message and the
	// command would vanish. Inline text becomes the starting value for
	// $ARGUMENTS.
	if len(cmd.Arguments) > 0 {
		m.openCustomCommandArgs(dialog.ActionRunCustomCommand{
			Name:      argName,
			Content:   cmd.Content,
			Arguments: cmd.Arguments,
			Skills:    cmd.Skills,
			Location:  cmd.Location,
		}, rawArgs)
		return func() tea.Msg { return nil }
	}

	content := commands.Expand(cmd, rawArgs, nil, m.com.Workspace.ActiveSkillByName).Message()

	// Include any user-attached skill chips so they are not
	// silently dropped when submitting via a slash command.
	for _, sa := range chips {
		content = skills.FormatContentXML(sa.Name, sa.Instructions) + "\n\n" + content
	}

	return m.sendInput(content, agent.QueuedInput{Text: value, Skills: skillNames(chips), EndsEdit: endsEdit})
}

// builtinDef defines a single builtin slash command. This is the single
// source of truth consumed by both buildSlashACItems (display) and
// tryExecuteBuiltinCommand (dispatch).
type builtinDef struct {
	name   string
	desc   string
	action func() tea.Cmd
}

// builtinCommands returns the list of builtin slash commands. The slice
// is rebuilt on each call because actions capture the receiver.
func (m *UI) builtinCommands() []builtinDef {
	return []builtinDef{
		{"new", "Start a new session", func() tea.Cmd {
			if !m.hasSession() {
				return util.ReportInfo("Already on the landing page")
			}
			return m.newSession()
		}},
		{"sessions", "Switch between sessions", m.openSessionsDialog},
		{"tree", "View session tree", func() tea.Cmd {
			return m.openDialog(dialog.TreeID)
		}},
		{"branch", "Branch from a message", func() tea.Cmd {
			return m.openDialog(dialog.BranchID)
		}},
		{reloadInstanceCommand, "Restart on the latest anvil binary", m.startReloadInstance},
	}
}

// noopCmd is a sentinel command that signals a builtin matched but produced
// no side-effect command. It prevents callers from falling through to the
// message-sending path.
var noopCmd tea.Cmd = func() tea.Msg { return nil }

// tryExecuteBuiltinCommand checks if value matches a builtin slash command
// (e.g. "/sessions", "/tree", "/branch"). Returns a non-nil tea.Cmd when
// matched (even if the action itself has no cmd), nil otherwise. Builtins
// don't accept arguments — only exact "/name" matches.
func (m *UI) tryExecuteBuiltinCommand(value string) tea.Cmd {
	name, ok := strings.CutPrefix(value, "/")
	if !ok {
		return nil
	}

	for _, b := range m.builtinCommands() {
		if name != b.name {
			continue
		}
		if cmd := b.action(); cmd != nil {
			return cmd
		}
		// Action matched but returned nil (e.g. openSessionsDialog
		// mutates state directly). Return a noop so the caller knows
		// the command was handled.
		return noopCmd
	}
	return nil
}

// closeSlashAC hides the slash autocomplete and optionally clears the
// textarea.
func (m *UI) closeSlashAC(clearText bool) {
	wasOpen := m.slashACOpen
	m.slashACOpen = false
	m.slashAC.Hide()
	if clearText && wasOpen {
		m.textarea.SetValue("")
	}
}

// extractSlashArgs extracts the raw argument string from the given textarea
// value. Given "/commit fix typo" and command name "commit", returns
// "fix typo".
func extractSlashArgs(textValue, cmdName string) string {
	prefix := "/" + cmdName
	if !strings.HasPrefix(textValue, prefix) {
		return ""
	}
	rest := textValue[len(prefix):]
	return strings.TrimLeft(rest, " ")
}

// insertCompletionText replaces the @query in the textarea with the given text.
// Returns false if the replacement cannot be performed.
func (m *UI) insertCompletionText(text string) bool {
	value := m.textarea.Value()
	if m.completionsStartIndex > len(value) {
		return false
	}

	word := m.textareaWord()
	endIdx := min(m.completionsStartIndex+len(word), len(value))
	newValue := value[:m.completionsStartIndex] + text + value[endIdx:]
	m.textarea.SetValue(newValue)
	m.textarea.MoveToEnd()
	m.textarea.InsertRune(' ')
	return true
}

// insertFileCompletion inserts the selected file path into the textarea,
// replacing the @query, and adds the file as an attachment.
func (m *UI) insertFileCompletion(path string) tea.Cmd {
	prevHeight := m.textarea.Height()
	if !m.insertCompletionText(path) {
		return nil
	}
	heightCmd := m.handleTextareaHeightChange(prevHeight)
	supportsImages := m.currentModelSupportsImages()

	fileCmd := func() tea.Msg {
		if !supportsImages && common.IsImagePath(path) {
			return util.NewWarnMsg(common.NoVisionWarning)
		}

		absPath, _ := filepath.Abs(path)

		if m.hasSession() {
			// Skip attachment if file was already read and hasn't been modified.
			lastRead := m.com.Workspace.FileTrackerLastReadTime(context.Background(), m.session.ID, absPath)
			if !lastRead.IsZero() {
				if info, err := os.Stat(path); err == nil && !info.ModTime().After(lastRead) {
					return nil
				}
			}
		} else if slices.Contains(m.sessionFileReads, absPath) {
			return nil
		}

		m.sessionFileReads = append(m.sessionFileReads, absPath)

		// Add file as attachment.
		content, err := os.ReadFile(path)
		if err != nil {
			// If it fails, let the LLM handle it later.
			return nil
		}

		return message.Attachment{
			FilePath: path,
			FileName: filepath.Base(path),
			MimeType: mimeOf(content),
			Content:  content,
		}
	}
	return tea.Batch(heightCmd, fileCmd)
}

// insertMCPResourceCompletion inserts the selected resource into the textarea,
// replacing the @query, and adds the resource as an attachment.
func (m *UI) insertMCPResourceCompletion(item completions.ResourceCompletionValue) tea.Cmd {
	displayText := cmp.Or(item.Title, item.URI)

	prevHeight := m.textarea.Height()
	if !m.insertCompletionText(displayText) {
		return nil
	}
	heightCmd := m.handleTextareaHeightChange(prevHeight)
	supportsImages := m.currentModelSupportsImages()

	resourceCmd := func() tea.Msg {
		contents, err := m.com.Workspace.ReadMCPResource(
			context.Background(),
			item.MCPName,
			item.URI,
		)
		if err != nil {
			slog.Warn("Failed to read MCP resource", "uri", item.URI, "error", err)
			return nil
		}
		if len(contents) == 0 {
			return nil
		}

		content := contents[0]
		var data []byte
		if content.Text != "" {
			data = []byte(content.Text)
		} else if len(content.Blob) > 0 {
			data = content.Blob
		}
		if len(data) == 0 {
			return nil
		}

		mimeType := item.MIMEType
		if mimeType == "" && content.MIMEType != "" {
			mimeType = content.MIMEType
		}
		if mimeType == "" {
			mimeType = "text/plain"
		}

		if !supportsImages && strings.HasPrefix(mimeType, "image/") {
			return util.NewWarnMsg(common.NoVisionWarning)
		}

		return message.Attachment{
			FilePath: item.URI,
			FileName: displayText,
			MimeType: mimeType,
			Content:  data,
		}
	}
	return tea.Batch(heightCmd, resourceCmd)
}

// completionsPosition returns the X and Y position for the completions popup.
func (m *UI) completionsPosition() image.Point {
	cur := m.textarea.Cursor()
	if cur == nil {
		return image.Point{
			X: m.layout.editor.Min.X,
			Y: m.layout.editor.Min.Y,
		}
	}
	return image.Point{
		X: cur.X + m.layout.editor.Min.X,
		Y: m.layout.editor.Min.Y + cur.Y,
	}
}

// textareaWord returns the current word at the cursor position.
func (m *UI) textareaWord() string {
	return m.textarea.Word()
}

// isWhitespace returns true if the byte is a whitespace character.
func isWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// isAgentBusy returns true if the agent coordinator exists and is currently
// busy processing a request.
func (m *UI) isAgentBusy() bool {
	return m.com.Workspace.AgentIsReady() &&
		m.com.Workspace.AgentIsBusy()
}

// isForegroundBusy is isAgentBusy for what only the user's own turn
// should lock: in a chief window, running leads don't count. Suspend, which
// stops the whole process, still uses isAgentBusy.
func (m *UI) isForegroundBusy() bool {
	if !m.inChiefWindow() {
		return m.isAgentBusy()
	}
	return m.com.Workspace.AgentIsReady() && m.com.Workspace.AgentIsForegroundBusy()
}

// hasSession returns true if there is an active session with a valid ID.
func (m *UI) hasSession() bool {
	return m.session != nil && m.session.ID != ""
}

// mimeOf detects the MIME type of the given content.
func mimeOf(content []byte) string {
	mimeBufferSize := min(512, len(content))
	return http.DetectContentType(content[:mimeBufferSize])
}

var readyPlaceholders = [...]string{
	"Ready!",
	"Ready...",
	"Ready?",
	"Ready for instructions",
}

var workingPlaceholders = [...]string{
	"Working!",
	"Working...",
	"Brrrrr...",
	"Prrrrrrrr...",
	"Processing...",
	"Thinking...",
}

// randomizePlaceholders selects random placeholder text for the textarea's
// ready and working states.
func (m *UI) randomizePlaceholders() {
	m.workingPlaceholder = workingPlaceholders[rand.Intn(len(workingPlaceholders))]
	m.readyPlaceholder = readyPlaceholders[rand.Intn(len(readyPlaceholders))]
}

// renderEditorView renders the editor view with attachments if any.
func (m *UI) renderEditorView(width int) string {
	var attachmentsView string
	if len(m.attachments.List()) > 0 || len(m.attachments.SkillList()) > 0 {
		attachmentsView = m.attachments.Render(width)
	}
	return strings.Join([]string{
		attachmentsView,
		m.textarea.View(),
		"", // margin at bottom of editor
	}, "\n")
}

// cacheSidebarLogo renders and caches the sidebar logo at the specified width.
func (m *UI) cacheSidebarLogo(width int) {
	m.sidebarLogo = renderLogo(m.com.Styles, true, width)
}

// initializeProject sends the project initialization prompt into the current session.
func (m *UI) initializeProject() tea.Cmd {
	return m.trackSend(func() tea.Msg {
		initPrompt, err := m.com.Workspace.InitializePrompt()
		if err != nil {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("Failed to initialize project: %v", err),
			}
		}
		return sendMessageMsg{Content: initPrompt, Untyped: true}
	})
}

func (msg sendMessageMsg) input() agent.QueuedInput {
	return agent.QueuedInput{Text: msg.Content, Attachments: msg.Attachments, Untyped: msg.Untyped}
}

// sendMessage sends a message with the given content and attachments.
// Editing it from the queue hands back content as typed.
func (m *UI) sendMessage(content string, attachments ...message.Attachment) tea.Cmd {
	return m.sendInput(content, agent.QueuedInput{Text: content, Attachments: attachments})
}

// sendInput sends the rendered prompt content with input's attachments,
// keeping input, what the user submitted, for editing it once queued.
func (m *UI) sendInput(content string, input agent.QueuedInput) tea.Cmd {
	if m.reloading {
		return m.freezeSend(content, input.Attachments)
	}
	if !m.com.Workspace.AgentIsReady() {
		return util.ReportError(fmt.Errorf("orchestrator agent is not initialized"))
	}

	sessionID, cmds, refusal := m.prepareSend()
	if refusal != nil {
		return refusal
	}
	// The send takes over ending the composer's edit, if it holds one.
	input.EndsEdit = input.EndsEdit && m.queue.TakeEdit(sessionID)
	if !input.EndsEdit && m.queuePaused && m.isBusy(sessionID) {
		cmds = append(cmds, util.ReportInfo("Queued behind the paused queue; resume it with alt+q"))
	}
	cmds = append(cmds, m.trackSend(m.runSend(context.Background(), sessionID, content, input)))
	return tea.Batch(cmds...)
}

// runSend runs content in sessionID, keeping input, what the user
// submitted, for a restart that refuses it to hand back.
func (m *UI) runSend(ctx context.Context, sessionID, content string, input agent.QueuedInput) func() tea.Msg {
	ws := m.com.Workspace
	era := m.hostEra
	return func() tea.Msg {
		err := ws.AgentRun(ctx, sessionID, content, input)
		switch {
		case err == nil, errors.Is(err, context.Canceled), errors.Is(err, workspace.ErrRestarting):
			return nil
		case errors.Is(err, workspace.ErrRestartRefused):
			return restartRefusedMsg{sessionID: sessionID, content: content, input: input, era: era}
		}
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("%v", err),
		}
	}
}

// ensureSession creates a session when none is open, the way the first
// message of a conversation does, and returns the command that loads it.
func (m *UI) ensureSession() (tea.Cmd, error) {
	if m.hasSession() {
		return nil, nil
	}
	newSession, err := m.com.Workspace.CreateSession(context.Background(), "New Session")
	if err != nil {
		return nil, err
	}
	if m.forceCompactMode {
		m.isCompact = true
	}
	var cmd tea.Cmd
	if newSession.ID != "" {
		m.session = &newSession
		cmd = m.loadSession(newSession.ID)
	}
	m.setState(uiChat, m.focus)
	return cmd, nil
}

const cancelTimerDuration = 2 * time.Second

// cancelTimerCmd creates a command that expires the cancel timer.
func cancelTimerCmd() tea.Cmd {
	return tea.Tick(cancelTimerDuration, func(time.Time) tea.Msg {
		return cancelTimerExpiredMsg{}
	})
}

// cancelAgent handles the cancel key press. The first press sets isCanceling to true
// and starts a timer. The second press (before the timer expires) actually
// cancels the agent.
func (m *UI) cancelAgent() tea.Cmd {
	sessionID := m.cancelTargetID()
	if sessionID == "" {
		return nil
	}

	if !m.com.Workspace.AgentIsReady() {
		return nil
	}

	if m.isCanceling {
		// Second escape press - actually cancel the agent.
		m.isCanceling = false
		notice := m.cancelSession(sessionID)
		// Stop the spinning todo indicator.
		m.todoIsSpinning = false
		m.renderPills()
		return notice
	}

	// First escape press - set canceling state and start timer.
	m.isCanceling = true
	return cancelTimerCmd()
}

// cancelSession cancels sessionID's run. Cancel keeps the queued prompts
// and pauses them, so the returned notice says so when there are any.
func (m *UI) cancelSession(sessionID string) tea.Cmd {
	queued := m.com.Workspace.AgentQueuedPrompts(sessionID)
	m.com.Workspace.AgentCancel(sessionID)
	if queued == 0 {
		return nil
	}
	return util.ReportInfo(common.Count(queued, "queued prompt") + " paused; resume or clear them with alt+q")
}

// openDialog opens a dialog by its ID.
func (m *UI) openDialog(id string) tea.Cmd {
	var cmds []tea.Cmd
	switch id {
	case dialog.SessionsID:
		if cmd := m.openSessionsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ModelsID:
		if cmd := m.openModelsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.CommandsID:
		if cmd := m.openCommandsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ReasoningID:
		if cmd := m.openReasoningDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.FilePickerID:
		if cmd := m.openFilesDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.SkillPickerID:
		if cmd := m.openSkillPickerDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.TreeID:
		if cmd := m.openTreeDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.BranchID:
		if cmd := m.openBranchDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.MCPPaletteID:
		if cmd := m.openMCPPaletteDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.QuitID:
		if cmd := m.openQuitDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.PinID:
		if cmd := m.openPinDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	default:
		// Unknown or not-yet-implemented dialog — show an info toast
		// so command palette entries merged before their modals exist
		// give user feedback instead of silently doing nothing.
		return util.ReportInfo(fmt.Sprintf("Not yet implemented: %s", id))
	}
	return tea.Batch(cmds...)
}

// openSkillPickerDialog opens the skill picker dialog.
func (m *UI) openSkillPickerDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.SkillPickerID) {
		m.dialog.BringToFront(dialog.SkillPickerID)
		return nil
	}

	var activeSkills []*skills.Skill
	for _, ss := range m.skillStates {
		if ss.State != skills.StateNormal {
			continue
		}
		if skill := m.activeSkills[ss.Name]; skill != nil {
			activeSkills = append(activeSkills, skill)
		}
	}

	sp := dialog.NewSkillPicker(m.com, activeSkills)
	m.dialog.OpenDialog(sp)
	return nil
}

// openMCPPaletteDialog opens the MCP palette dialog.
func (m *UI) openMCPPaletteDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.MCPPaletteID) {
		m.dialog.BringToFront(dialog.MCPPaletteID)
		return nil
	}

	// Build entries from config + current state. Routes are in memory
	// in the coordinator and their sizes measured at registration, so
	// reading them here is cheap.
	routes, routesReady := m.com.Workspace.MCPRoutes()
	var entries []dialog.MCPPaletteEntry
	for _, mcpCfg := range m.com.Config().MCP.Sorted() {
		state, ok := m.mcpStates[mcpCfg.Name]
		if !ok {
			continue
		}
		entry := dialog.MCPPaletteEntry{
			Name:        mcpCfg.Name,
			Description: mcpCfg.MCP.LazyDescription,
			NeedsAuth:   state.NeedsAuth,
			State:       state.State,
			Counts:      state.Counts,
		}
		applyMCPRoute(&entry, routes, routesReady)
		entries = append(entries, entry)
	}

	d := dialog.NewMCPPalette(m.com, entries)
	m.dialog.OpenDialog(d)
	return nil
}

// applyMCPRoute labels entry with its server's route.
func applyMCPRoute(entry *dialog.MCPPaletteEntry, routes []agenttools.MCPRouteInfo, ready bool) {
	if !ready {
		entry.Route = "route pending"
		return
	}
	for _, route := range routes {
		if route.Server != entry.Name {
			continue
		}
		entry.Route = route.ShortString()
		return
	}
}

// openTreeDialog opens the session tree dialog.
func (m *UI) openTreeDialog() tea.Cmd {
	if !m.hasSession() {
		return util.ReportInfo("No active session")
	}
	if m.dialog.ContainsDialog(dialog.TreeID) {
		m.dialog.BringToFront(dialog.TreeID)
		return nil
	}

	d, err := dialog.NewTree(m.com, m.session.ID, m.session.LeafMessageID)
	if err != nil {
		return util.ReportError(err)
	}
	m.dialog.OpenDialog(d)
	return nil
}

// openBranchDialog opens the branch picker dialog.
func (m *UI) openBranchDialog() tea.Cmd {
	if !m.hasSession() {
		return util.ReportInfo("No active session")
	}
	if m.session.LeafMessageID == "" {
		return util.ReportInfo("No messages to branch from")
	}
	if m.dialog.ContainsDialog(dialog.BranchID) {
		m.dialog.BringToFront(dialog.BranchID)
		return nil
	}

	d, err := dialog.NewBranch(m.com, m.session.LeafMessageID)
	if err != nil {
		return util.ReportError(err)
	}
	m.dialog.OpenDialog(d)
	return nil
}

// handleNavigateTree handles navigation to a tree/branch node. If the agent
// is busy, it cancels and polls until idle before proceeding.
func (m *UI) handleNavigateTree(msg dialog.ActionNavigateTree) tea.Cmd {
	if !m.hasSession() {
		return nil
	}
	if m.branchNavigation != nil || m.branchRestoring {
		return util.ReportWarn("Please wait for navigation to finish.")
	}
	if cmd := m.features.blockNavigation(); cmd != nil {
		return cmd
	}
	if m.branchReturn != nil && !m.branchReturn.originalDraft.isEmpty() {
		return util.ReportWarn("Return to pre-branch conversation, then send or clear its draft before branching again.")
	}
	m.branchNavigation = &branchReturnSnapshot{
		sessionID:        m.session.ID,
		originalDraft:    m.captureComposer(),
		originalHistory:  m.promptHistory,
		originalViewport: m.chat.branchViewport(),
	}
	return m.cancelThenNavigate(msg)
}

func (m *UI) cancelThenNavigate(msg dialog.ActionNavigateTree) tea.Cmd {
	// Report navigation before the async leaf move so no job wake starts
	// a turn on the branch being left.
	m.navigating = true
	m.syncComposerState()
	if m.com.Workspace.AgentIsSessionBusy(m.session.ID) {
		sessionID := m.session.ID
		m.com.Workspace.AgentCancel(sessionID)
		return tea.Batch(
			util.ReportInfo("Cancelling..."),
			m.pollAgentIdle(msg, sessionID, 0),
		)
	}
	return m.navigateToTreeNode(msg)
}

// maxIdlePolls is the maximum number of polls before giving up on cancel.
const maxIdlePolls = 25 // 25 * 200ms = 5s

// pollAgentIdle returns a command that waits 200ms then sends a
// checkAgentIdleMsg to poll whether the agent has stopped.
func (m *UI) pollAgentIdle(nav dialog.ActionNavigateTree, sessionID string, attempt int) tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg {
		return checkAgentIdleMsg{nav: nav, sessionID: sessionID, attempt: attempt}
	})
}

// handleCheckAgentIdle checks if the agent is idle and either proceeds
// with navigation or schedules another poll. Uses the original session
// ID from the cancel request so a session switch during polling doesn't
// cause a mismatch.
func (m *UI) handleCheckAgentIdle(msg checkAgentIdleMsg) tea.Cmd {
	if !m.hasSession() || m.session.ID != msg.sessionID {
		m.branchNavigation = nil
		m.branchRestoring = false
		m.navigating = false
		return nil
	}
	if !m.com.Workspace.AgentIsSessionBusy(msg.sessionID) {
		return m.navigateToTreeNode(msg.nav)
	}
	if msg.attempt >= maxIdlePolls {
		return m.handleNavigateTreeDone(navigateTreeDoneMsg{err: fmt.Errorf("timed out waiting for agent to stop")})
	}
	return m.pollAgentIdle(msg.nav, msg.sessionID, msg.attempt+1)
}

// navigateToTreeNode moves the session leaf pointer and reloads the chat.
func (m *UI) navigateToTreeNode(msg dialog.ActionNavigateTree) tea.Cmd {
	if m.session == nil {
		m.navigating = false
		return nil
	}
	targetLeafID := msg.MessageID
	switch {
	case msg.Role != message.User:
	case isSentMessage(msg.Source):
		// Editing a message the user sent: go to just before it.
		targetLeafID = msg.ParentMessageID
	default:
		// A notice or summary isn't the user's to edit: land on it.
		msg.Role = ""
	}

	ws := m.com.Workspace
	sessionID := m.session.ID
	snapshot := m.branchNavigation
	restore := m.branchRestoreSnapshot

	return func() tea.Msg {
		ctx := context.Background()
		if snapshot != nil {
			source, err := ws.GetSession(ctx, sessionID)
			if err != nil {
				return navigateTreeDoneMsg{err: err}
			}
			saved := *snapshot
			saved.leafID = source.LeafMessageID
			snapshot = &saved
		}

		// Move the leaf pointer.
		if err := ws.MoveLeaf(ctx, sessionID, targetLeafID); err != nil {
			return navigateTreeDoneMsg{err: err, snapshot: snapshot}
		}

		// Give the branch the background results it started that reached
		// another branch, or arrived while the user was on one. A failure
		// leaves them to the next turn.
		leafID := targetLeafID
		var carryErr error
		if targetLeafID != "" {
			// Bounded: the carry waits for the session to be idle, and a
			// stuck run must not leave the navigation unfinished.
			carryCtx, cancel := context.WithTimeout(ctx, carryTimeout)
			carried, err := ws.AgentCarryResults(carryCtx, sessionID)
			cancel()
			if err != nil {
				slog.Warn("Failed to carry background results to the branch", "session_id", sessionID, "error", err)
				carryErr = err
			}
			if carried != "" {
				leafID = carried
			}
		}

		// Reload the session and branch path in the command (not in
		// Update) to avoid doing IO in the Bubble Tea update loop.
		sess, err := ws.GetSession(ctx, sessionID)
		if err != nil {
			return navigateTreeDoneMsg{err: err, snapshot: snapshot, movedLeaf: true}
		}

		var msgs []message.Message
		if leafID != "" {
			msgs, err = ws.GetBranchPath(ctx, leafID)
			if err != nil {
				return navigateTreeDoneMsg{err: err, snapshot: snapshot, movedLeaf: true}
			}
		}

		return navigateTreeDoneMsg{
			session:  &sess,
			leafID:   leafID,
			messages: msgs,
			source:   msg.Source,
			role:     msg.Role,
			snapshot: snapshot,
			restore:  restore,
			carryErr: carryErr,
		}
	}
}

// carryTimeout bounds carrying background results to a branch the user
// moved to; past it, they arrive with the user's next message.
const carryTimeout = 10 * time.Second

// navigateTreeDoneMsg is sent after the leaf pointer has been moved,
// the session reloaded, and the branch path fetched. All IO happens
// inside the command; Update only mutates state.
type navigateTreeDoneMsg struct {
	err       error // Set when the move or reload failed.
	movedLeaf bool
	// carryErr is set when the branch's background results couldn't be
	// carried to it; navigation still completed.
	carryErr error
	snapshot *branchReturnSnapshot
	restore  *branchReturnSnapshot
	session  *session.Session
	leafID   string
	messages []message.Message
	source   message.Message
	role     message.MessageRole
}

// handleNavigateTreeDone rebuilds the chat view after the leaf pointer has
// been moved, and optionally pre-fills the editor for user messages.
func (m *UI) handleNavigateTreeDone(msg navigateTreeDoneMsg) tea.Cmd {
	m.navigating = false
	if msg.err != nil {
		if msg.movedLeaf && !m.branchRestoring && msg.snapshot != nil {
			m.pendingBranch = msg.snapshot
		}
		m.branchNavigation = nil
		m.branchRestoring = false
		m.branchRestoreSnapshot = nil
		return util.ReportError(msg.err)
	}

	var cmds []tea.Cmd
	if !m.hasSession() || m.session.ID != msg.session.ID {
		return nil
	}
	m.branchNavigation = nil
	m.branchRestoring = false
	m.branchRestoreSnapshot = nil

	m.session = msg.session
	m.clearDrillStack()

	m.setSessionMessages(msg.messages)

	if len(msg.messages) == 0 {
		m.lastUserMessageTime = 0
	}

	prevHeight := m.textarea.Height()
	switch {
	case msg.restore != nil:
		if m.pendingBranch == msg.restore {
			m.pendingBranch = nil
		}
		if m.branchReturn == msg.restore {
			m.branchReturn = nil
		}
		m.restoreComposer(msg.restore.originalDraft)
		m.promptHistory = msg.restore.originalHistory
	case msg.role == message.User:
		// Pre-fill editor for user messages.
		m.restoreComposer(composerFromMessage(msg.source, m.com.Workspace.ActiveSkillByName, m.customCommands))
	}
	if msg.restore == nil && msg.snapshot != nil {
		m.pendingBranch = msg.snapshot
	}
	if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if msg.carryErr != nil {
		cmds = append(cmds, util.ReportWarn("Couldn't bring this branch its background results; they arrive with your next message."))
	}

	m.focus = uiFocusEditor
	cmds = append(cmds, m.textarea.Focus())
	m.chat.Blur()
	m.updateLayoutAndSize()
	if msg.restore != nil {
		m.chat.restoreBranchViewport(msg.restore.originalViewport)
	}

	return tea.Batch(cmds...)
}

// openPinDialog opens the pin management dialog for the active session.
func (m *UI) openPinDialog() tea.Cmd {
	if m.session == nil {
		return nil
	}
	if m.dialog.ContainsDialog(dialog.PinID) {
		m.dialog.BringToFront(dialog.PinID)
		return nil
	}

	// Fetch the session fresh: the pin state may have changed in another
	// process since it was loaded.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sess, err := m.com.Workspace.GetSession(ctx, m.session.ID)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(dialog.NewPin(m.com, sess))
	return nil
}

// setSessionPinCmd persists a pin change requested by the pin dialog.
func (m *UI) setSessionPinCmd(msg dialog.ActionSetSessionPin) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := m.com.Workspace.SetSessionPin(ctx, msg.SessionID, msg.Pinned, msg.Note)
		if err != nil {
			return util.NewErrorMsg(err)
		}
		switch {
		case !msg.Pinned:
			return util.NewInfoMsg("Session unpinned")
		case msg.WasPinned:
			return util.NewInfoMsg("Pin note updated")
		default:
			return util.NewInfoMsg("Session pinned")
		}
	}
}

func (m *UI) quit() tea.Cmd {
	if m.pinSettling {
		return util.ReportInfo("Saving pin changes…")
	}
	if !m.pinSettled && m.session != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		sess, err := m.com.Workspace.GetSession(ctx, m.session.ID)
		cancel()
		switch {
		case err != nil:
			slog.Warn("Failed to read pin state at quit", "error", err)
		case sess.Pinned:
			m.dialog.CloseDialog(dialog.CommandsID)
			m.dialog.CloseDialog(dialog.QuitID)
			m.dialog.OpenDialog(dialog.NewQuitPinned(m.com, sess, m.queue.QueueLossWarning()))
			return nil
		}
	}
	return tea.Quit
}

// openQuitDialog opens the quit confirmation dialog. When the active
// session is pinned (choke point A: pin state is re-read from the DB at
// prompt time), the pinned settle variant opens instead, unless quitting
// interrupts background task calls: the plain dialog lists them first, and
// confirming it reaches the pinned variant through choke point B. A host's
// background task calls run on, so they never hold back the pinned prompt
// and the plain dialog lists them as kept.
func (m *UI) openQuitDialog() tea.Cmd {
	// A settle write is in flight: ignore the quit request so a plain
	// quit cannot race the write.
	if m.pinSettling {
		return util.ReportInfo("Saving pin changes…")
	}

	if m.dialog.ContainsDialog(dialog.QuitID) {
		// Bring to front
		m.dialog.BringToFront(dialog.QuitID)
		return nil
	}

	tasks := m.runningBackgroundTasks()
	keepRunning := m.com.Workspace.BackgroundTasksOutliveWindow()
	if (keepRunning || len(tasks) == 0) && !m.pinSettled && m.session != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		sess, err := m.com.Workspace.GetSession(ctx, m.session.ID)
		cancel()
		if err != nil {
			slog.Warn("Failed to read pin state at quit", "error", err)
		}
		if err == nil && sess.Pinned {
			m.dialog.OpenDialog(dialog.NewQuitPinned(m.com, sess, m.queue.QueueLossWarning()))
			return nil
		}
	}

	var warnings []string
	if (m.branchReturn != nil && !m.branchReturn.originalDraft.isEmpty()) || (m.pendingBranch != nil && !m.pendingBranch.originalDraft.isEmpty()) {
		warnings = append(warnings, "A saved pre-branch draft will be lost.")
	}
	if w := m.queue.QueueLossWarning(); w != "" {
		warnings = append(warnings, w)
	}
	m.dialog.OpenDialog(dialog.NewQuit(m.com, strings.Join(warnings, " "), backgroundTaskLabels(tasks, time.Now()), keepRunning))
	return nil
}

// settlePinAndQuitCmd persists the quit-time settle choice (if any) and
// then quits. The write happens synchronously inside the command so the
// emitted quit message cannot race the persist. Keep-pin with an
// unchanged note performs no DB write. On a failed write the app must
// not quit: a pinSettleFailedMsg resets the settled flag and surfaces
// the error instead. The write is bounded by a timeout so a hung
// backend cannot leave pinSettling set forever and brick quitting.
func (m *UI) settlePinAndQuitCmd(msg dialog.ActionQuitSettled) tea.Cmd {
	return func() tea.Msg {
		if msg.Unpin || msg.NoteChanged {
			note := msg.Note
			if msg.Unpin {
				note = ""
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := m.com.Workspace.SetSessionPin(ctx, msg.SessionID, !msg.Unpin, note)
			if err != nil {
				return pinSettleFailedMsg{err: err}
			}
		}
		return tea.QuitMsg{}
	}
}

// pinSettleFailedMsg reports a failed quit-time pin settle write.
type pinSettleFailedMsg struct{ err error }

// openModelsDialog opens the models dialog.
func (m *UI) openModelsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.ModelsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.ModelsID)
		return nil
	}

	isOnboarding := m.state == uiOnboarding
	modelsDialog, err := dialog.NewModels(m.com, isOnboarding)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(modelsDialog)

	return nil
}

// openCommandsDialog opens the commands dialog.
func (m *UI) openCommandsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.CommandsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.CommandsID)
		return nil
	}

	var sessionID string
	hasSession := m.session != nil
	if hasSession {
		sessionID = m.session.ID
	}
	hasTodos := hasSession && hasIncompleteTodos(m.session.Todos)
	hasQueue := m.hasQueuePill()

	commands, err := dialog.NewCommands(m.com, sessionID, hasSession, hasTodos, hasQueue, m.branchReturn != nil, m.customCommands, m.mcpPrompts)
	if err != nil {
		return util.ReportError(err)
	}

	commands.SetFeatureEntries(m.features.paletteEntries())
	if m.inChiefWindow() {
		commands.SetChiefWindow()
	}
	m.dialog.OpenDialog(commands)

	return commands.InitialCmd()
}

// openReasoningDialog opens the reasoning effort dialog.
func (m *UI) openReasoningDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.ReasoningID) {
		m.dialog.BringToFront(dialog.ReasoningID)
		return nil
	}

	reasoningDialog, err := dialog.NewReasoning(m.com)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(reasoningDialog)
	return nil
}

// openSessionsDialog opens the sessions dialog. If the dialog is already open,
// it brings it to the front. Otherwise, it will list all the sessions and open
// the dialog.
func (m *UI) openSessionsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.SessionsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.SessionsID)
		return nil
	}

	selectedSessionID := ""
	if m.session != nil {
		selectedSessionID = m.session.ID
	}

	dialog, err := dialog.NewSessions(m.com, selectedSessionID)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(dialog)
	return nil
}

// openFilesDialog opens the file picker dialog.
func (m *UI) openFilesDialog() tea.Cmd {
	if !m.currentModelSupportsImages() {
		return util.ReportWarn(common.NoVisionWarning)
	}
	if m.dialog.ContainsDialog(dialog.FilePickerID) {
		// Bring to front
		m.dialog.BringToFront(dialog.FilePickerID)
		return nil
	}

	filePicker, cmd := dialog.NewFilePicker(m.com)
	filePicker.SetImageCapabilities(&m.caps)
	m.dialog.OpenDialog(filePicker)

	return cmd
}

// openPermissionsDialog opens the permissions dialog for a permission request.
func (m *UI) openPermissionsDialog(perm permission.PermissionRequest) tea.Cmd {
	// Close any existing permissions dialog first.
	m.dialog.CloseDialog(dialog.PermissionsID)

	// Get diff mode from config.
	var opts []dialog.PermissionsOption
	if diffMode := m.com.Config().Options.TUI.DiffMode; diffMode != "" {
		opts = append(opts, dialog.WithDiffMode(diffMode == "split"))
	}

	handle := m.com.Workspace.AgentBackgroundRequester(perm.SessionID)
	if handle != "" {
		opts = append(opts, dialog.WithRequester(handle))
	}

	permDialog := dialog.NewPermissions(m.com, perm, opts...)
	m.dialog.OpenDialogWithGrace(permDialog)
	return nil
}

// handlePermissionNotification updates tool items when permission state changes.
func (m *UI) handlePermissionNotification(notification permission.PermissionNotification) {
	// Update the root and every drill-in chat, not just the visible one:
	// a subagent's tool may sit under a thinking or tool drill-in.
	status := chat.ToolStatusAwaitingPermission
	switch {
	case notification.Granted:
		status = chat.ToolStatusRunning
	case notification.Deferred:
		status = chat.ToolStatusWaitingForRestart
	}
	for _, item := range m.toolItemsByCallID(notification.ToolCallID) {
		item.SetStatus(status)
	}
	if notification.RequestID != "" {
		m.endPrompt(notification.RequestID)
	}
}

// handleAgentNotification translates domain agent events into desktop
// notifications using the UI notification backend.
func (m *UI) handleAgentNotification(n notify.Notification) tea.Cmd {
	switch n.Type {
	case notify.TypeAgentFinished:
		var cmds []tea.Cmd
		cmds = append(cmds, m.sendNotification(notification.Notification{
			Title:   "Anvil is waiting...",
			Message: fmt.Sprintf("Agent's turn completed in \"%s\"", n.SessionTitle),
		}))
		return tea.Batch(cmds...)
	case notify.TypeRunFailed:
		if n.SessionTitle == "" {
			return util.ReportError(errors.New(n.Error))
		}
		return util.ReportError(fmt.Errorf("%s: %s", n.SessionTitle, n.Error))
	case notify.TypePermissionWaiting:
		msg := fmt.Sprintf("%q is waiting for permission", n.Detail)
		if n.SessionTitle != "" {
			msg = n.SessionTitle + ": " + msg
		}
		return tea.Batch(
			util.ReportWarn(msg),
			m.sendNotification(notification.Notification{Title: "Anvil is waiting...", Message: msg}),
		)
	default:
		return nil
	}
}

// newSession clears the current session state and prepares for a new session.
// The actual session creation happens when the user sends their first message.
// Returns a command to reload prompt history.
func (m *UI) newSession() tea.Cmd {
	if !m.hasSession() {
		return nil
	}
	if m.inChiefWindow() {
		return util.ReportWarn(chiefWindowOnlyMsg)
	}
	if m.reloading {
		return util.ReportWarn(reloadInProgressMsg)
	}

	m.clearDrillStack()
	m.clearBranchState()
	m.session = nil
	m.sidebarOffset = 0
	m.sessionFileReads = nil
	m.setState(uiLanding, uiFocusEditor)
	m.textarea.Focus()
	m.chat.Blur()
	m.chat.ClearMessages()
	m.attachments.Reset()
	m.pillsExpanded = false
	m.promptQueue = 0
	m.queuePaused = false
	m.pillsView = ""
	m.historyReset()
	agenttools.ResetCache()
	return tea.Batch(
		func() tea.Msg {
			m.com.Workspace.LSPStopAll(context.Background())
			return nil
		},
		m.loadPromptHistory(),
	)
}

// handlePasteMsg handles a paste message.
func (m *UI) handlePasteMsg(msg tea.PasteMsg) tea.Cmd {
	// Normalize \r\n before the textarea sanitizer sees it.
	msg.Content = strings.ReplaceAll(msg.Content, "\r\n", "\n")

	if m.dialog.HasDialogs() {
		return m.handleDialogMsg(msg)
	}

	if cmd, ok := m.features.preemptInput(msg); ok {
		return cmd
	}

	if m.focus != uiFocusEditor {
		return nil
	}

	if hasPasteExceededThreshold(msg) {
		return func() tea.Msg {
			content := []byte(msg.Content)
			if int64(len(content)) > common.MaxAttachmentSize {
				return util.ReportWarn("Paste is too big (>5mb)")
			}
			name := fmt.Sprintf("paste_%d.txt", m.pasteIdx())
			mimeBufferSize := min(512, len(content))
			mimeType := http.DetectContentType(content[:mimeBufferSize])
			return message.Attachment{
				FileName: name,
				FilePath: name,
				MimeType: mimeType,
				Content:  content,
			}
		}
	}

	// Attempt to parse pasted content as file paths. If possible to parse,
	// all files exist and are valid, add as attachments.
	// Otherwise, paste as text.
	paths := fsext.ParsePastedFiles(msg.Content)
	allExistsAndValid := func() bool {
		if len(paths) == 0 {
			return false
		}
		for _, path := range paths {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				return false
			}
			if !common.IsImagePath(path) {
				return false
			}
		}
		return true
	}
	if !allExistsAndValid() {
		m.closeSlashAC(true)
		prevHeight := m.textarea.Height()
		return m.updateTextareaWithPrevHeight(msg, prevHeight)
	}
	if !m.currentModelSupportsImages() {
		// Keep the pasted paths as text so nothing the user pasted is lost.
		m.closeSlashAC(true)
		prevHeight := m.textarea.Height()
		return tea.Batch(
			m.updateTextareaWithPrevHeight(msg, prevHeight),
			util.ReportWarn(common.NoVisionWarning),
		)
	}

	var cmds []tea.Cmd
	for _, path := range paths {
		cmds = append(cmds, m.handleFilePathPaste(path))
	}
	return tea.Batch(cmds...)
}

func hasPasteExceededThreshold(msg tea.PasteMsg) bool {
	var (
		lineCount = 0
		colCount  = 0
	)
	for line := range strings.SplitSeq(msg.Content, "\n") {
		lineCount++
		colCount = max(colCount, len(line))

		if lineCount > pasteLinesThreshold || colCount > pasteColsThreshold {
			return true
		}
	}
	return false
}

// handleFilePathPaste handles a pasted file path.
func (m *UI) handleFilePathPaste(path string) tea.Cmd {
	return func() tea.Msg {
		fileInfo, err := os.Stat(path)
		if err != nil {
			return util.ReportError(err)
		}
		if fileInfo.IsDir() {
			return util.ReportWarn("Cannot attach a directory")
		}
		if fileInfo.Size() > common.MaxAttachmentSize {
			return util.ReportWarn("File is too big (>5mb)")
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return util.ReportError(err)
		}

		mimeBufferSize := min(512, len(content))
		mimeType := http.DetectContentType(content[:mimeBufferSize])
		fileName := filepath.Base(path)
		return message.Attachment{
			FilePath: path,
			FileName: fileName,
			MimeType: mimeType,
			Content:  content,
		}
	}
}

// pasteImageFromClipboard reads image data from the system clipboard and
// creates an attachment. If no image data is found, it falls back to
// interpreting clipboard text as a file path.
func (m *UI) pasteImageFromClipboard() tea.Msg {
	imageData, err := readClipboard(clipboardFormatImage)
	if int64(len(imageData)) > common.MaxAttachmentSize {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  "File too large, max 5MB",
		}
	}
	name := fmt.Sprintf("paste_%d.png", m.pasteIdx())
	if err == nil {
		return message.Attachment{
			FilePath: name,
			FileName: name,
			MimeType: mimeOf(imageData),
			Content:  imageData,
		}
	}

	textData, textErr := readClipboard(clipboardFormatText)
	if textErr != nil || len(textData) == 0 {
		return nil // Clipboard is empty or does not contain an image
	}

	path := strings.TrimSpace(string(textData))
	path = strings.ReplaceAll(path, "\\ ", " ")
	if _, statErr := os.Stat(path); statErr != nil {
		return nil // Clipboard does not contain an image or valid file path
	}

	if !common.IsImagePath(path) {
		return util.NewInfoMsg("File type is not a supported image format")
	}

	fileInfo, statErr := os.Stat(path)
	if statErr != nil {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("Unable to read file: %v", statErr),
		}
	}
	if fileInfo.Size() > common.MaxAttachmentSize {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  "File too large, max 5MB",
		}
	}

	content, readErr := os.ReadFile(path)
	if readErr != nil {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("Unable to read file: %v", readErr),
		}
	}

	return message.Attachment{
		FilePath: path,
		FileName: filepath.Base(path),
		MimeType: mimeOf(content),
		Content:  content,
	}
}

var pasteRE = regexp.MustCompile(`paste_(\d+).txt`)

func (m *UI) pasteIdx() int {
	result := 0
	for _, at := range m.attachments.List() {
		found := pasteRE.FindStringSubmatch(at.FileName)
		if len(found) == 0 {
			continue
		}
		idx, err := strconv.Atoi(found[1])
		if err == nil {
			result = max(result, idx)
		}
	}
	return result + 1
}

// drawSessionDetails draws the session details in compact mode.
func (m *UI) drawSessionDetails(scr uv.Screen, area uv.Rectangle) {
	if m.session == nil {
		return
	}

	s := m.com.Styles

	width := area.Dx() - s.CompactDetails.View.GetHorizontalFrameSize()
	height := area.Dy() - s.CompactDetails.View.GetVerticalFrameSize()

	title := s.CompactDetails.Title.Width(width).MaxHeight(2).Render(m.session.Title)
	blocks := []string{
		title,
		"",
		m.modelInfo(width),
		"",
	}

	detailsHeader := lipgloss.JoinVertical(
		lipgloss.Left,
		blocks...,
	)

	version := s.CompactDetails.Version.Width(width).AlignHorizontal(lipgloss.Right).Render(version.Version)

	remainingHeight := height - lipgloss.Height(detailsHeader) - lipgloss.Height(version)

	const maxSectionWidth = 50
	sectionWidth := max(1, min(maxSectionWidth, width/4-2)) // account for spacing between sections
	maxItemsPerSection := remainingHeight - 3               // Account for section title and spacing

	lspSection := m.lspInfo(sectionWidth, maxItemsPerSection, false)
	mcpSection := m.mcpInfo(sectionWidth, maxItemsPerSection, false)
	skillsSection := m.skillsInfo(sectionWidth, maxItemsPerSection, false)
	sections := lipgloss.JoinHorizontal(lipgloss.Top, lspSection, " ", mcpSection, " ", skillsSection)
	uv.NewStyledString(
		s.CompactDetails.View.
			Width(area.Dx()).
			Render(
				lipgloss.JoinVertical(
					lipgloss.Left,
					detailsHeader,
					sections,
					version,
				),
			),
	).Draw(scr, area)
}

func (m *UI) runMCPPrompt(clientID, promptID string, arguments map[string]string) tea.Cmd {
	load := m.trackSend(func() tea.Msg {
		prompt, err := m.com.Workspace.GetMCPPrompt(clientID, promptID, arguments)
		if err != nil {
			// TODO: make this better
			return util.ReportError(err)()
		}

		if prompt == "" {
			return nil
		}
		var line strings.Builder
		line.WriteString("/")
		line.WriteString(promptID)
		for _, k := range slices.Sorted(maps.Keys(arguments)) {
			if v := strings.TrimSpace(arguments[k]); v != "" {
				fmt.Fprintf(&line, " %s=%q", k, v)
			}
		}
		return sendMessageMsg{
			Content: commands.FormatExpansionXML(line.String(), "", prompt),
		}
	})

	var cmds []tea.Cmd
	if cmd := m.dialog.StartLoading(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	cmds = append(cmds, load, func() tea.Msg {
		return closeDialogMsg{}
	})

	return tea.Sequence(cmds...)
}

func (m *UI) handleStateChanged() tea.Cmd {
	return func() tea.Msg {
		m.com.Workspace.UpdateAgentModel(context.Background())
		return mcpStateChangedMsg{
			states: m.com.Workspace.MCPGetStates(),
		}
	}
}

func handleMCPPromptsEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		ws.MCPRefreshPrompts(context.Background(), name)
		return nil
	}
}

func handleMCPToolsEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		ws.RefreshMCPTools(context.Background(), name)
		return nil
	}
}

func handleMCPResourcesEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		ws.MCPRefreshResources(context.Background(), name)
		return nil
	}
}

func (m *UI) copyChatHighlight() tea.Cmd {
	text := m.activeChat().HighlightContent()
	return common.CopyToClipboardWithCallback(
		text,
		"Selected text copied to clipboard",
		func() tea.Msg {
			m.activeChat().ClearMouse()
			return nil
		},
	)
}

// toggleAnthropicAuthMode cycles the Anthropic provider auth mode
// through auto → api-key → oauth → auto, persists the change, and
// reloads the agent model so the new credentials take effect
// immediately. If the provider is dropped during reload (credentials
// for the new mode are missing) a warning is reported instead of a
// success message.
func (m *UI) toggleAnthropicAuthMode() tea.Msg {
	cfg := m.com.Config()
	if cfg == nil {
		return util.ReportError(errors.New("configuration not found"))()
	}
	anthropicCfg, ok := cfg.Providers.Get("anthropic")
	if !ok {
		return util.ReportError(errors.New("Anthropic provider not configured"))() //nolint:staticcheck
	}

	var newMode config.AuthMode
	var label string
	switch anthropicCfg.AuthMode {
	case config.AuthModeAPIKey:
		newMode = config.AuthModeOAuth
		label = "OAuth"
	case config.AuthModeOAuth:
		newMode = config.AuthModeAuto
		label = "auto"
	default:
		newMode = config.AuthModeAPIKey
		label = "API key"
	}

	if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "providers.anthropic.auth_mode", string(newMode)); err != nil {
		return util.ReportError(err)()
	}
	if err := m.com.Workspace.UpdateAgentModel(context.TODO()); err != nil {
		return util.ReportError(err)()
	}

	// SetConfigField auto-reloads config, which re-runs provider
	// validation and may drop the provider when credentials for the
	// new mode are missing. Surface that instead of a success toast.
	if cfg := m.com.Config(); cfg != nil {
		if _, ok := cfg.Providers.Get("anthropic"); !ok {
			return util.ReportWarn("Anthropic auth mode set to " + label + ", but no matching credentials were found — provider is unavailable")()
		}
	}
	return util.NewInfoMsg("Anthropic auth mode switched to " + label)
}

func (m *UI) enableDockerMCP() tea.Msg {
	ctx := context.Background()
	if err := m.com.Workspace.EnableDockerMCP(ctx); err != nil {
		return util.ReportError(err)()
	}

	return util.NewInfoMsg("Docker MCP enabled and started successfully")
}

func (m *UI) disableDockerMCP() tea.Msg {
	if err := m.com.Workspace.DisableDockerMCP(); err != nil {
		return util.ReportError(err)()
	}

	return util.NewInfoMsg("Docker MCP disabled successfully")
}

// renderLogo renders the Anvil logo with the given styles and dimensions.
func renderLogo(t *styles.Styles, compact bool, width int) string {
	return logo.Render(t.Logo.GradCanvas, version.Version, compact, logo.Opts{
		VersionColor: t.Logo.VersionColor,
		Width:        width,
		RandomColor:  true,
	})
}

// splitPatterns splits a pattern-field value into individual permission
// patterns joined by " && ", trimming whitespace and dropping empties.
// An empty field yields a single empty pattern so callers still write a
// tool-level rule (e.g. MCP tools, whose input is never pattern-matched).
func splitPatterns(s string) []string {
	parts := strings.Split(s, " && ")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

// cycleYoloLevel advances the workspace yolo level through the
// Off → Auto → Standard → Off cycle, updates the editor prompt, and returns
// the new level. One press from auto brings the confirm prompts back. Full
// is left out, since the level is the whole host's and a stray press would
// drop every rule for its leads too; only --yolo=full sets it, and a press
// from it turns yolo off.
func (m *UI) cycleYoloLevel() config.YoloLevel {
	var next config.YoloLevel
	switch m.com.Workspace.PermissionYoloLevel() {
	case config.YoloOff:
		next = config.YoloAuto
	case config.YoloAuto:
		next = config.YoloStandard
	default:
		next = config.YoloOff
	}
	m.com.Workspace.PermissionSetYoloLevel(next)
	m.refreshEditorPrompt()
	return next
}

// cycleBouncerMode advances the workspace's runtime bouncer
// mode through the Off → Shadow → Enforce → Off cycle and returns the new
// mode. This is a runtime-only change: it never writes config.
func (m *UI) cycleBouncerMode() permission.BouncerMode {
	var next permission.BouncerMode
	switch m.com.Workspace.PermissionBouncerMode() {
	case permission.BouncerOff:
		next = permission.BouncerShadow
	case permission.BouncerShadow:
		next = permission.BouncerEnforce
	default:
		next = permission.BouncerOff
	}
	m.com.Workspace.PermissionSetBouncerMode(next)
	m.refreshEditorPrompt()
	return next
}

// handleCycleBouncerKey cycles the bouncer mode from the keyboard and
// reports the new mode, or explains why nothing happened.
func (m *UI) handleCycleBouncerKey() tea.Cmd {
	if !m.com.Workspace.PermissionBouncerConfigured() {
		return util.ReportInfo("No bouncer configured")
	}
	return util.ReportInfo("Bouncer: " + string(m.cycleBouncerMode()))
}

// triageNudgeThreshold is the minimum number of unresolved permission
// decisions in the lookback window that triggers the startup nudge to run
// "anvil permissions triage".
const triageNudgeThreshold = 50

// triageNudgeLookback is how far back unresolved permission decisions are
// counted for the startup nudge, and how often a triage run is expected.
const triageNudgeLookback = 7 * 24 * time.Hour

// checkTriageNudge checks once at startup whether enough unresolved
// permission decisions have piled up in the last week to recommend
// running permission triage, returning a [triageNudgeMsg] if so. The
// one-time guard against showing it more than once lives on the model and
// is applied when the message is handled in Update, not here.
func (m *UI) checkTriageNudge() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		count, err := m.com.Workspace.PermissionUnresolvedCount(ctx, time.Now().Add(-triageNudgeLookback))
		if err != nil {
			slog.Debug("Failed to count unresolved permission decisions", "error", err)
			return nil
		}
		if count < triageNudgeThreshold {
			return nil
		}
		if last := m.com.Workspace.PermissionLastTriage(); !last.IsZero() && time.Since(last) < triageNudgeLookback {
			return nil
		}
		return triageNudgeMsg{count: count}
	}
}
