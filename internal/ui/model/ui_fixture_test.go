package model

import (
	"context"
	"errors"
	"image"
	"image/color"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/autocomplete"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/notification"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

// fakeHost is a featureHost that records what a feature asks of it.
type fakeHost struct {
	session *session.Session
	overlay *dialog.Overlay
	keyMap  KeyMap
	// viewedChild is the drilled-in subagent session on screen, and
	// drilledChild the root chat's child it belongs to, when another.
	viewedChild  string
	drilledChild string
	restored     []string
	relayouts    int
	// chatItems are the items shown in the root chat, in order.
	chatItems   []chat.MessageItem
	quitOpens   int
	chatFocused bool
	foldToggles int
	foldsOpen   bool
	noFolds     bool
	quits       int
	// notified are the desktop notifications a feature sent.
	notified []notification.Notification
	// mainArea is what MainArea reports; drillInsCleared counts
	// ClearDrillIns calls.
	mainArea        image.Rectangle
	drillInsCleared int
}

func (h *fakeHost) Notify(n notification.Notification) tea.Cmd {
	h.notified = append(h.notified, n)
	return nil
}

func (h *fakeHost) MainArea() image.Rectangle { return h.mainArea }
func (h *fakeHost) ClearDrillIns()            { h.drillInsCleared++ }

func (*fakeHost) InvalidateDiagrams()        {}
func (*fakeHost) AppBackground() color.Color { return nil }
func (*fakeHost) PushDrillIn(*Chat, string)  {}

func (h *fakeHost) SessionID() string {
	if h.session == nil {
		return ""
	}
	return h.session.ID
}

func (h *fakeHost) Dialogs() *dialog.Overlay     { return h.overlay }
func (h *fakeHost) Relayout()                    { h.relayouts++ }
func (h *fakeHost) KeyMap() KeyMap               { return h.keyMap }
func (h *fakeHost) ViewedChildSessionID() string { return h.viewedChild }

func (h *fakeHost) DrilledChildSessionID() string {
	if h.drilledChild != "" {
		return h.drilledChild
	}
	return h.viewedChild
}

func (h *fakeHost) RestoreToComposer(text string) {
	h.restored = append(h.restored, text)
}

func (h *fakeHost) ShowChatItem(item chat.MessageItem) tea.Cmd {
	h.chatItems = append(h.chatItems, item)
	return nil
}

func (h *fakeHost) RootChatItem(id string) chat.MessageItem {
	for _, item := range h.chatItems {
		if item.ID() == id {
			return item
		}
	}
	return nil
}

func (h *fakeHost) OpenQuitDialog() tea.Cmd {
	h.quitOpens++
	return nil
}

func (h *fakeHost) Quit() tea.Cmd {
	h.quits++
	return nil
}

func (h *fakeHost) ToolItems(callID string) []chat.ToolMessageItem {
	var out []chat.ToolMessageItem
	for _, item := range h.chatItems {
		if tool, ok := item.(chat.ToolMessageItem); ok && tool.ID() == callID {
			out = append(out, tool)
		}
	}
	return out
}

func (h *fakeHost) ChatFocused() bool { return h.chatFocused }

func (h *fakeHost) ToggleAllFolds() (open, ok bool) {
	h.foldToggles++
	if h.noFolds {
		return false, false
	}
	h.foldsOpen = !h.foldsOpen
	return h.foldsOpen, true
}

func (h *fakeHost) RemoveChatItem(id string) {
	h.chatItems = slices.DeleteFunc(h.chatItems, func(item chat.MessageItem) bool { return item.ID() == id })
}

// uiTestWorkspace records the calls the UI makes.
type uiTestWorkspace struct {
	workspace.Workspace

	sessions map[string]session.Session
	runs     []string

	// diagramsOff turns options.tui.diagrams off.
	diagramsOff bool
	history     []message.Message
	// busy marks sessions with a run in flight; cancelled and historyFor
	// record what was cancelled and whose prompt history was loaded.
	busy       map[string]bool
	anyBusy    bool
	queued     map[string]int
	queuedList map[string][]agent.QueuedItem
	paused     map[string]bool
	dialogOpen map[string]bool
	endedEdits []string
	// onEndEdit runs inside AgentEndQueueEdit.
	onEndEdit func(id string)
	// clearedQueues records AgentClearQueue calls.
	clearedQueues []string
	// inputs records the raw input of each AgentRun, and runErr is what
	// each returns.
	inputs       []agent.QueuedInput
	runErr       error
	summarizeErr error
	cancelled    []string
	historyFor   []string
	// commands and commandsErr are what CustomCommands returns, and
	// prompts what MCPPromptCommands returns.
	commands    []commands.CustomCommand
	commandsErr error
	prompts     []commands.MCPPrompt
	// skillStates and builtin are the workspace's skills.
	skillStates []*skills.SkillState
	builtin     []*skills.Skill
	// lsp are the workspace's LSP clients, and resources its MCP
	// resources.
	lsp       map[string]workspace.LSPClientInfo
	resources []workspace.MCPResource
	// active are the active skills by name.
	active map[string]*skills.Skill
	// chief is the chief session this process holds, or "".
	chief string
}

func (w *uiTestWorkspace) ChiefSessionID() string { return w.chief }

func (w *uiTestWorkspace) ActiveSkillByName(name string) *skills.Skill { return w.active[name] }

func newUITestWorkspace() *uiTestWorkspace {
	return &uiTestWorkspace{sessions: map[string]session.Session{
		"sess-1": {ID: "sess-1", Title: "Mine"},
	}}
}

func (*uiTestWorkspace) AgentIsReady() bool                  { return true }
func (w *uiTestWorkspace) AgentIsSessionBusy(id string) bool { return w.busy[id] }
func (w *uiTestWorkspace) AgentIsBusy() bool                 { return w.anyBusy }
func (w *uiTestWorkspace) AgentQueuedPrompts(id string) int {
	if w.queuedList != nil {
		return len(w.queuedList[id])
	}
	return w.queued[id]
}

func (w *uiTestWorkspace) AgentQueuedItems(id string) []agent.QueuedItem {
	return w.queuedList[id]
}
func (w *uiTestWorkspace) AgentQueuePaused(id string) bool { return w.paused[id] }

func (w *uiTestWorkspace) AgentCancel(id string)                            { w.cancelled = append(w.cancelled, id) }
func (*uiTestWorkspace) WorkingDir() string                                 { return "/work" }
func (*uiTestWorkspace) SetComposerState(string, bool, bool, bool)          {}
func (*uiTestWorkspace) ListSessionJobs(string) []shell.JobInfo             { return nil }
func (w *uiTestWorkspace) LSPGetStates() map[string]workspace.LSPClientInfo { return w.lsp }

func (*uiTestWorkspace) LSPGetDiagnosticCounts(string) lsp.DiagnosticCounts {
	return lsp.DiagnosticCounts{}
}

func (w *uiTestWorkspace) CustomCommands() ([]commands.CustomCommand, error) {
	return w.commands, w.commandsErr
}

func (w *uiTestWorkspace) MCPPromptCommands() []commands.MCPPrompt { return w.prompts }
func (w *uiTestWorkspace) MCPResources() []workspace.MCPResource   { return w.resources }

func (*uiTestWorkspace) ParseAgentToolSessionID(string) (string, string, bool) {
	return "", "", false
}
func (*uiTestWorkspace) PermissionYoloLevel() config.YoloLevel { return config.YoloOff }
func (*uiTestWorkspace) PermissionBouncerConfigured() bool     { return false }
func (w *uiTestWorkspace) DiagramsEnabled() bool               { return !w.diagramsOff }
func (w *uiTestWorkspace) Config() *config.Config {
	return &config.Config{
		Options:   &config.Options{TUI: &config.TUIOptions{}},
		Providers: csync.NewMap[string, config.ProviderConfig](),
	}
}

func (*uiTestWorkspace) FileTrackerListReadFiles(context.Context, string) ([]string, error) {
	return nil, nil
}

func (*uiTestWorkspace) ListMessages(context.Context, string) ([]message.Message, error) {
	return nil, nil
}

func (w *uiTestWorkspace) ListUserMessages(_ context.Context, id string) ([]message.Message, error) {
	w.historyFor = append(w.historyFor, id)
	return w.history, nil
}

func (w *uiTestWorkspace) ListUserMessagesByWorkingDir(context.Context, string) ([]message.Message, error) {
	return w.history, nil
}

func (*uiTestWorkspace) ReloadConfigAndPlugins(context.Context) workspace.ReloadReport {
	return workspace.ReloadReport{}
}

// Skills returns the active skills among the states, as the workspace
// does.
func (w *uiTestWorkspace) Skills() workspace.SkillCatalog {
	c := workspace.SkillCatalog{States: w.skillStates, Builtin: w.builtin}
	for _, ss := range w.skillStates {
		if skill := w.active[ss.Name]; skill != nil && ss.State == skills.StateNormal {
			c.Active = append(c.Active, skill)
		}
	}
	return c
}

func (w *uiTestWorkspace) GetSession(_ context.Context, id string) (session.Session, error) {
	s, ok := w.sessions[id]
	if !ok {
		return session.Session{}, errors.New("no session " + id)
	}
	return s, nil
}

func (w *uiTestWorkspace) CreateSession(_ context.Context, title string) (session.Session, error) {
	s := session.Session{ID: "new-session", Title: title}
	w.sessions[s.ID] = s
	return s, nil
}

func (*uiTestWorkspace) InitializePrompt() (string, error) { return "Initialize tally", nil }

func (w *uiTestWorkspace) AgentRun(_ context.Context, _ string, prompt string, input agent.QueuedInput) error {
	w.runs = append(w.runs, prompt)
	w.inputs = append(w.inputs, input)
	return w.runErr
}

func (w *uiTestWorkspace) AgentEditQueued(id, itemID string) (agent.QueuedInput, error) {
	for i, item := range w.queuedList[id] {
		if item.ID == itemID {
			w.queuedList[id] = slices.Delete(w.queuedList[id], i, i+1)
			w.paused[id] = true
			return item.Input, nil
		}
	}
	return agent.QueuedInput{}, agent.ErrNotQueued
}

func (w *uiTestWorkspace) AgentSummarize(context.Context, string) error { return w.summarizeErr }

func (w *uiTestWorkspace) AgentSetQueueDialogOpen(id string, open bool) { w.dialogOpen[id] = open }
func (w *uiTestWorkspace) AgentClearQueue(id string)                    { w.clearedQueues = append(w.clearedQueues, id) }

func (w *uiTestWorkspace) AgentEndQueueEdit(id string) {
	w.endedEdits = append(w.endedEdits, id)
	if w.onEndEdit != nil {
		w.onEndEdit(id)
	}
}

// uiFixture drives a UI with a uiTestWorkspace through Update.
type uiFixture struct {
	u  *UI
	ws *uiTestWorkspace
}

func newUIFixture(t *testing.T) *uiFixture {
	t.Helper()
	ws := newUITestWorkspace()
	u := newTestUI()
	u.com.Workspace = ws
	u.queue = newQueueControls(uiHost{u}, u.com, ws)
	u.keyMap = DefaultKeyMap()
	u.dialog = dialog.NewOverlay()
	sty := u.com.Styles.Attachments
	renderer := attachments.NewRenderer(sty)
	u.attachments = attachments.New(renderer, attachments.Keymap{})
	u.slashAC = autocomplete.New(nil, 10)
	sess := ws.sessions["sess-1"]
	u.session = &sess
	u.customCommands = []commands.CustomCommand{{
		ID: "project:demo", Name: "demo", Source: "project", Content: "BODY $ARGUMENTS",
	}}
	u.updateLayoutAndSize()
	return &uiFixture{u: u, ws: ws}
}

// run runs cmd, feeding the UI messages it produces back through Update,
// and returns the status messages.
func (f *uiFixture) run(cmd tea.Cmd) []util.InfoMsg {
	var infos []util.InfoMsg
	queue := cmdMsgs(cmd)
	for len(queue) > 0 {
		msg := queue[0]
		queue = queue[1:]
		switch msg := msg.(type) {
		case util.InfoMsg:
			infos = append(infos, msg)
		case loadSessionMsg, util.AgentDrillInMsg, userCommandsLoadedMsg, agentDrillInSessionLoadedMsg, mcpPromptsLoadedMsg, skillsLoadedMsg, activeSkillsLoadedMsg:
			_, next := f.u.Update(msg)
			queue = append(queue, cmdMsgs(next)...)
		}
	}
	return infos
}

func (f *uiFixture) press(k tea.KeyPressMsg) []util.InfoMsg {
	_, cmd := f.u.Update(k)
	return f.run(cmd)
}

// submit sends text from the editor, as pressing enter does.
func (f *uiFixture) submit(text string) []util.InfoMsg {
	f.u.focus = uiFocusEditor
	f.u.textarea.SetValue(text)
	return f.press(tea.KeyPressMsg{Code: tea.KeyEnter})
}

// dialogAction delivers action as if the front dialog had returned it.
func (f *uiFixture) dialogAction(action dialog.Action) []util.InfoMsg {
	f.u.dialog.OpenDialog(&stubDialog{id: "stub", action: action})
	cmd := f.u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	f.u.dialog.CloseDialog("stub")
	return f.run(cmd)
}
