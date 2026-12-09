package model

import (
	"cmp"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

// subagentSteerMaxInputLines is how tall the composer's input grows before
// it scrolls.
const subagentSteerMaxInputLines = 5

// subagentSteerWorkspace is what steering a subagent needs from the
// workspace.
type subagentSteerWorkspace interface {
	AgentSteerSubagent(childSessionID, text string, interrupt bool) error
	AgentCancelSubagent(childSessionID string) bool
	AgentSubagentRunning(childSessionID string) bool
	AgentSubagentQueuedMessages(childSessionID string) []agent.PendingSteer
	AgentRemoveSubagentSteer(childSessionID, id string) error
	AgentTakeBackSubagentSteer(childSessionID, id string) (string, error)
	AgentTakeReturnedSteers(rootSessionID string) []agent.SubagentSteersReturned
	ParseAgentToolSessionID(sessionID string) (messageID, toolCallID string, ok bool)
	subagentSteerLeads
}

// subagentSteerHost is what the composer asks of UI beyond featureHost.
type subagentSteerHost interface {
	featureHost
	// ViewedSubagent describes the subagent on screen; reading has no side
	// effects.
	ViewedSubagent() viewedSubagent
	// LaidOutFooterLines is the drill-in footer's height as last laid
	// out.
	LaidOutFooterLines() int
	// SubmitInputOr sends input to the root session as if typed in the
	// composer: it runs, queues, or runs as a command. It reports whether
	// input was consumed. A send that fails, at once or when its run is
	// refused, delivers failed(reason) in place of the error toast.
	SubmitInputOr(input agent.QueuedInput, failed func(reason string) tea.Msg) (tea.Cmd, bool)
	// ChiefLead is the lead row of sessionID as the Leads feature last
	// loaded it, or false when it isn't one of the chief's leads.
	ChiefLead(sessionID string) (workspace.ChiefLead, bool)
}

// viewedSubagent is what the composer shows about the subagent on screen.
type viewedSubagent struct {
	// label is its breadcrumb label, "Fixer: Add rollback".
	label string
	// startedAt is when its current call started, zero when unknown.
	startedAt time.Time
	// tool is the tool it's running, "" when none.
	tool string
	// width is the main area's, 0 before the first layout.
	width int
}

// subagentSteer is the message composer under a drilled-in subagent. It
// sends the subagent a message at its next step (steer), or cutting off
// its running tool (interrupt), and cancels it (Esc). It keeps a draft per
// subagent, and gives back steers a task call ended without reading. In
// the chief window a lead's composer also answers its questions, sends to
// the chief once the lead has stopped, and takes a second Esc to cancel.
type subagentSteer struct {
	host   subagentSteerHost
	com    *common.Common
	ws     subagentSteerWorkspace
	now    func() time.Time
	input  textarea.Model
	keys   subagentSteerKeys
	child  string
	drafts map[string]string
	// width is the input's.
	width int
	// modes is the delivery mode for child.
	modes steerModeState
	// selected is the ID of the queued message selected in place of the
	// input, or "".
	selected string
	// lead is child's lead row in the chief window, nil for any other
	// subagent.
	lead *workspace.ChiefLead
	// cancelArmed is the lead one more Esc cancels, or "".
	cancelArmed string
	// starting is the stopped lead an answer from here resumed, until its
	// call is seen running or ends, or "". nudged is set when Enter was
	// pressed while it started.
	starting string
	nudged   bool
	// answering are the questions answered from here, by ID.
	answering map[int64]answerInFlight
}

type subagentSteerKeys struct {
	Focus, Send, Interrupt, Newline, Cancel key.Binding
	// Up, Down and Remove move through and delete queued messages.
	Up, Down, Remove key.Binding
	// Leads opens the Leads panel, so it passes through the input.
	Leads key.Binding
	// Back is the chat's key back out of the drill-in, which the chief
	// window's footer shows.
	Back key.Binding
}

func newSubagentSteer(host subagentSteerHost, com *common.Common, ws subagentSteerWorkspace) *subagentSteer {
	input := textarea.New()
	input.SetStyles(com.Styles.Editor.Textarea)
	input.ShowLineNumbers = false
	input.CharLimit = -1
	input.DynamicHeight = true
	input.MinHeight = 1
	input.MaxHeight = subagentSteerMaxInputLines
	input.Placeholder = "Message this subagent"
	km := host.KeyMap()
	f := &subagentSteer{
		host:  host,
		com:   com,
		ws:    ws,
		now:   time.Now,
		input: input,
		keys: subagentSteerKeys{
			Focus:     key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "message")),
			Send:      km.Editor.SendMessage,
			Interrupt: km.SubagentInterrupt,
			Newline:   km.Editor.Newline,
			Cancel:    km.Chat.Cancel,
			Up:        key.NewBinding(key.WithKeys("up"), key.WithHelp("↑", "queued")),
			Down:      key.NewBinding(key.WithKeys("down"), key.WithHelp("↓", "input")),
			Remove:    key.NewBinding(key.WithKeys("delete", "backspace"), key.WithHelp("del", "remove")),
			Leads:     km.Leads,
			Back:      key.NewBinding(key.WithKeys("left"), key.WithHelp("←", "back")),
		},
		drafts:    make(map[string]string),
		answering: make(map[int64]answerInFlight),
	}
	f.input.SetPromptFunc(promptWidth, f.prompt)
	return f
}

// prompt draws the delivery-mode badge on the first line and the main
// composer's dots below.
func (f *subagentSteer) prompt(info textarea.PromptInfo) string {
	t := f.com.Styles.Editor
	if info.LineNumber > 0 {
		if info.Focused {
			return t.PromptNormalFocused.Render()
		}
		return t.PromptNormalBlurred.Render()
	}
	return f.badge(f.modes.mode, info.Focused).Render()
}

// sync switches the input to the draft of the subagent on screen, with
// its lead row, and sizes it to the main area. It runs on input and
// messages, never while rendering.
func (f *subagentSteer) sync() string {
	child := f.viewedChild()
	if child != f.child {
		if f.child != "" {
			f.drafts[f.child] = f.input.Value()
		}
		f.child = child
		f.input.SetValue(f.drafts[child])
		delete(f.drafts, child)
		f.input.Blur()
		f.selected, f.lead, f.cancelArmed, f.starting = "", nil, "", ""
		f.input.Placeholder = "Message this subagent"
		f.modes.reset(f.currentModes())
		f.applyLead()
	}
	if w := f.host.ViewedSubagent().width; child != "" && w > 0 {
		f.setWidth(w)
	}
	return child
}

// viewedChild returns the subagent on screen when it's one a task call
// can run in, or "".
func (f *subagentSteer) viewedChild() string {
	child := f.host.ViewedChildSessionID()
	if _, _, ok := f.ws.ParseAgentToolSessionID(child); !ok {
		return ""
	}
	return child
}

func (f *subagentSteer) setWidth(w int) {
	if w != f.width {
		f.width = w
		f.input.SetWidth(w)
	}
}

// currentModes lists the delivery modes open for the synced subagent.
func (f *subagentSteer) currentModes() []steerMode {
	return steerModes(f.answerable(), f.child != "" && f.ws.AgentSubagentRunning(f.child))
}

// relayout lays the screen out again when the footer's height differs
// from the laid-out one, so the chat above gives up or takes back rows.
func (f *subagentSteer) relayout() {
	lines := 0
	if v := f.DrillInFooter(); v != nil {
		lines = v.Lines()
	}
	if lines != f.host.LaidOutFooterLines() {
		f.host.Relayout()
	}
}

// PreemptInput implements preemptInputFeature. While a subagent's chat is
// on screen it claims Esc (so Esc can't cancel the main run from here),
// and keys and pastes while the input has focus.
func (f *subagentSteer) PreemptInput(msg tea.Msg) (tea.Cmd, bool) {
	child := f.sync()
	if child == "" {
		return nil, false
	}
	cmd, ok := f.preempt(child, msg)
	if ok {
		f.relayout()
	}
	return cmd, ok
}

func (f *subagentSteer) preempt(child string, msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		if !f.input.Focused() || !f.canType(child) {
			return nil, false
		}
		f.selected = ""
		var cmd tea.Cmd
		f.input, cmd = f.input.Update(msg)
		return cmd, true
	case tea.KeyPressMsg:
		return f.handleKey(child, msg)
	}
	return nil, false
}

// canType reports whether the composer takes input for child: while it
// runs, or, for a lead, to answer it or message the chief.
func (f *subagentSteer) canType(child string) bool {
	return f.ws.AgentSubagentRunning(child) || (child == f.child && f.lead != nil)
}

func (f *subagentSteer) handleKey(child string, msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if key.Matches(msg, f.keys.Leads) {
		return nil, false
	}
	if key.Matches(msg, f.keys.Cancel) {
		return f.cancel(child), true
	}
	if !f.canType(child) {
		f.input.Blur()
		return nil, false
	}
	if !f.input.Focused() {
		if key.Matches(msg, f.keys.Focus) {
			return f.input.Focus(), true
		}
		return nil, false
	}
	if f.selected != "" {
		if cmd, ok := f.queueKey(child, msg); ok {
			return cmd, true
		}
	}
	switch {
	case key.Matches(msg, f.keys.Focus):
		f.input.Blur()
		return nil, true
	case key.Matches(msg, f.keys.Up) && f.input.Value() == "" && f.selectNewest(child):
		return nil, true
	case key.Matches(msg, f.keys.Interrupt):
		f.modes.cycle(f.currentModes())
		return nil, true
	case key.Matches(msg, f.keys.Newline):
		f.input.InsertRune('\n')
		return nil, true
	case key.Matches(msg, f.keys.Send):
		return f.send(child), true
	}
	var cmd tea.Cmd
	f.input, cmd = f.input.Update(msg)
	return cmd, true
}

// cancel handles Esc: it leaves a focused input first, so abandoning a
// draft never ends the subagent, then cancels the subagent's task call.
func (f *subagentSteer) cancel(child string) tea.Cmd {
	if f.input.Focused() {
		f.input.Blur()
		f.selected = ""
		return nil
	}
	switch {
	case !f.ws.AgentSubagentRunning(child) && f.lead != nil:
		return util.ReportInfo("This lead isn't running. Go back with ← to cancel the chief's turn.")
	case !f.ws.AgentSubagentRunning(child):
		return util.ReportInfo("This subagent isn't running. Go back to cancel the main run.")
	case f.lead != nil && f.cancelArmed != child:
		// Esc also closes the Leads panel, so one habitual press mustn't
		// end a long-running lead.
		f.cancelArmed = child
		return cancelTimerCmd()
	case f.ws.AgentCancelSubagent(child):
		return util.ReportInfo("Cancelled subagent")
	default:
		return util.ReportInfo("The subagent is already returning its result.")
	}
}

// send sends the draft in the shown mode, then returns to the default
// mode.
func (f *subagentSteer) send(child string) tea.Cmd {
	text := strings.TrimSpace(f.input.Value())
	switch {
	case text == "":
		return nil
	case f.modes.mode.kind == steerAnswer:
		return f.answer(child, f.modes.mode.question, text)
	case f.ws.AgentSubagentRunning(child):
		return f.steer(child, text)
	case f.starting == child:
		// The hint says so: a toast would be lost under the answer's.
		f.nudged = true
		return nil
	case f.lead != nil:
		return f.forwardToChief(child, text)
	default:
		return util.ReportWarn("Message not sent: this subagent has stopped. Its parent resumes it.")
	}
}

// steer queues text for the running subagent, cutting off its running
// tool in interrupt mode.
func (f *subagentSteer) steer(child, text string) tea.Cmd {
	interrupt := f.modes.mode.kind == steerInterrupt
	if err := f.ws.AgentSteerSubagent(child, text, interrupt); err != nil {
		return util.ReportWarn("Message not sent: " + err.Error())
	}
	f.input.Reset()
	f.modes.reset(f.currentModes())
	switch {
	case interrupt && f.lead != nil:
		return util.ReportInfo("Interrupting the lead with your message")
	case interrupt:
		return util.ReportInfo("Interrupting subagent with your message")
	case f.lead != nil:
		return util.ReportInfo("Message queued for the lead's next step")
	}
	return util.ReportInfo("Message queued for the subagent's next step")
}

// Observe implements feature. On every message it gives back the steers
// the current session's task calls ended without delivering, so a dropped
// nudge event can't lose them; another session's wait until it's shown.
// Their call is over, so the subagent's input is closed; they go to the
// main editor, where the human can pass them to the orchestrator. It also
// lays the screen out again when the footer's height has changed, as when
// steers queue or are read.
func (f *subagentSteer) Observe(msg tea.Msg) tea.Cmd {
	if size, ok := msg.(tea.WindowSizeMsg); ok && f.host.ViewedSubagent().width <= 0 {
		f.setWidth(size.Width)
	}
	switch msg := msg.(type) {
	case cancelTimerExpiredMsg:
		f.cancelArmed = ""
	case pubsub.Event[agent.SubagentCallChanged]:
		// The lease is taken before the call's row, so the lead counts as
		// running by its first event.
		if msg.Payload.SessionID == f.starting {
			f.starting = ""
		}
	}
	if f.sync() == f.child {
		if _, ok := msg.(leadsChangedMsg); ok {
			f.applyLead()
		}
	}
	f.relayout()
	root := f.host.SessionID()
	if root == "" {
		return nil
	}
	var cmds []tea.Cmd
	returned := f.ws.AgentTakeReturnedSteers(root)
	for _, r := range returned {
		f.host.RestoreToComposer(strings.Join(r.Steers, "\n\n"))
		cmds = append(cmds, util.ReportWarn(r.Reason+" Your message is back in the main editor."))
	}
	return tea.Batch(cmds...)
}

// HandleMsg implements feature. It claims its own messages, and the nudge
// that steers were handed back, which Observe has already taken.
func (f *subagentSteer) HandleMsg(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case pubsub.Event[agent.SubagentSteersReturned]:
		return nil, true
	case steerAnswerSentMsg:
		return f.answerSent(msg), true
	case steerForwardFailedMsg:
		return f.forwardFailed(msg), true
	}
	return nil, false
}

func (f *subagentSteer) HandleKey(tea.KeyPressMsg) (tea.Cmd, bool)  { return nil, false }
func (f *subagentSteer) HandleAction(dialog.Action) (tea.Cmd, bool) { return nil, false }

// DrillInFooter implements drillInFooterFeature. It only reads: until the
// next input or message syncs the feature to a newly viewed subagent, the
// footer shows that subagent's saved draft, unfocused.
func (f *subagentSteer) DrillInFooter() footerView {
	child := f.viewedChild()
	if child == "" {
		return nil
	}
	v := f.host.ViewedSubagent()
	footer := subagentSteerFooter{
		f:       f,
		id:      identityOf(v.label),
		running: f.ws.AgentSubagentRunning(child),
		tool:    v.tool,
		chief:   f.ws.ChiefSessionID() != "",
	}
	if child == f.child && f.lead != nil {
		footer.lead, footer.id.kind = f.lead, "lead"
		footer.id.title = cmp.Or(f.lead.Title, footer.id.title)
		footer.cancelArmed = f.cancelArmed == child
		footer.starting = f.starting == child
		footer.nudged = footer.starting && f.nudged
	}
	if footer.running {
		footer.queued = f.ws.AgentSubagentQueuedMessages(child)
		if !v.startedAt.IsZero() {
			footer.elapsed = f.now().Sub(v.startedAt)
		}
	}
	draft := f.drafts[child]
	if child == f.child {
		footer.focused, footer.modes, footer.selected = f.input.Focused(), f.modes, f.selected
		footer.modeList = f.currentModes()
		draft = f.input.Value()
		if f.canType(child) {
			footer.input = strings.Split(f.input.View(), "\n")
		}
	}
	if footer.input == nil {
		footer.input = []string{footer.staticInput(draft)}
	}
	return footer
}

// subagentIdentity is who the composer addresses.
type subagentIdentity struct {
	// kind is the agent type as shown, lower case.
	kind  string
	title string
}

// identityOf reads the agent type and description off a breadcrumb label
// ("Fixer: Add rollback").
func identityOf(label string) subagentIdentity {
	kind, title, ok := strings.Cut(label, ": ")
	if !ok {
		kind, title = "subagent", label
	}
	return subagentIdentity{kind: strings.ToLower(kind), title: title}
}
