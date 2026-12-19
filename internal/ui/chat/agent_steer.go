package chat

import (
	"cmp"
	"encoding/json"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/charmbracelet/x/ansi"
)

// steerKind is how a task call that resumes a subagent delivered its
// message. A steer's item describes the message, not the subagent's work,
// so it never shows the call as completed or counts the subagent's turns
// as its own.
type steerKind int

const (
	// notSteer is a call that starts a subagent, or a foreground resume,
	// which runs the subagent as its own work.
	notSteer steerKind = iota
	steerSending
	steerQueued
	steerResumed
	steerRefused
	steerCancelled
)

// steerDelivery is how each steerKind's delivery reads: briefly on its
// chat row, and in full in its drill-in.
var steerDelivery = map[steerKind]struct{ word, sentence string }{
	steerSending:   {"sending", "Sending."},
	steerQueued:    {"queued, read at next step", "It was still running, so the message was queued for it. It reads the message at its next step, and its result will show what it did with it."},
	steerResumed:   {"resumed in background", "It wasn't running, so it was resumed in the background with this message. Its result arrives as a notice."},
	steerRefused:   {"not delivered", "Not delivered: "},
	steerCancelled: {"cancelled", "Cancelled before it was delivered."},
}

// taskParams is the item's task call input.
func (a *AgentToolMessageItem) taskParams() agent.TaskParams {
	var params agent.TaskParams
	_ = json.Unmarshal([]byte(a.toolCall.Input), &params)
	return params
}

// delivery is how the item's tool result says the call delivered its
// message, empty when it doesn't say.
func (a *AgentToolMessageItem) delivery() agent.TaskResponseMetadata {
	var meta agent.TaskResponseMetadata
	if a.result != nil {
		_ = json.Unmarshal([]byte(a.result.Metadata), &meta)
	}
	return meta
}

// steerKind reports how the item's call delivered its message, or
// notSteer. A call that resumes a running subagent queues its message;
// in the background, one that resumes a stopped subagent resumes it.
func (a *AgentToolMessageItem) steerKind() steerKind {
	params := a.taskParams()
	if params.Resume == "" {
		return notSteer
	}
	background := a.lead || params.RunInBackground
	meta := a.delivery()
	switch {
	case a.Status() == ToolStatusCanceled && background:
		return steerCancelled
	case a.result == nil && background:
		return steerSending
	case a.result == nil:
		return notSteer
	case a.result.IsError && background:
		return steerRefused
	case a.result.IsError:
		return notSteer
	case meta.Delivery == agent.TaskDeliveryQueued:
		return steerQueued
	case a.backgroundCall() || meta.Delivery == agent.TaskDeliveryBackground:
		return steerResumed
	case a.lead:
		// Older results carry no delivery, and a chief's resume that
		// left no background row was queued.
		return steerQueued
	}
	return notSteer
}

// steerTargetName names the subagent a steer went to: a lead's title and
// the command its call named, or another subagent's type and description.
func (a *AgentToolMessageItem) steerTargetName() string {
	params := a.taskParams()
	if !a.lead {
		return agentDisplayName(taskAgentType(params), oneLineSpace.Replace(params.Description), "")
	}
	var started struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal([]byte(a.toolCall.Input), &started)
	name := leadTitle(params)
	if started.Command != "" {
		name += " /" + started.Command
	}
	return name
}

// steerTitle is a steer's header: "Steer → " and its target.
func (a *AgentToolMessageItem) steerTitle() string {
	return "Steer " + styles.ArrowRightIcon + " " + a.steerTargetName()
}

// targetNoun is what a steer's target is called.
func (a *AgentToolMessageItem) targetNoun() string {
	if a.lead {
		return "lead"
	}
	return "subagent"
}

// SteerTarget is the session of the subagent the item's call steered, or
// "" when it isn't a steer or its result doesn't say.
func (a *AgentToolMessageItem) SteerTarget() string {
	switch a.steerKind() {
	case steerQueued:
		return a.delivery().ChildSessionID
	case steerResumed:
		return cmp.Or(a.childSessionID, a.delivery().ChildSessionID)
	}
	return ""
}

// SetTargetState records the steered subagent's state as its drill-in
// shows it, such as "working" or "needs you".
func (a *AgentToolMessageItem) SetTargetState(state string) {
	a.targetState = state
}

// targetStateWord is the steered subagent's state: the one recorded for
// the drill-in, else what its background row says, else "".
func (a *AgentToolMessageItem) targetStateWord() string {
	if a.targetState != "" {
		return a.targetState
	}
	if !a.backgroundCall() {
		return ""
	}
	if a.background.running || a.background.state == session.SubagentCallRunning {
		return "working"
	}
	return string(a.background.state)
}

// steerIcon is a steer's header icon: pending while it's sent, the error
// or cancelled icon when it wasn't delivered, else the steer arrow.
func steerIcon(sty *styles.Styles, kind steerKind) string {
	switch kind {
	case steerSending:
		return sty.Tool.IconPending.String()
	case steerRefused:
		return sty.Tool.IconError.String()
	case steerCancelled:
		return sty.Tool.IconCancelled.String()
	}
	return sty.Tool.IconSteer.String()
}

// renderSteer renders a steer's row: the header, its delivery with a
// preview of the message, and for a resume, the subagent's state and the
// work it has done since, labelled as the subagent's.
func (a *AgentToolMessageItem) renderSteer(sty *styles.Styles, kind steerKind, width int, opts *ToolRenderOpts) string {
	header := toolHeaderWithIcon(sty, steerIcon(sty, kind), a.steerTitle(), width, opts)
	if opts.Compact {
		return header
	}
	sep := sty.Tool.StatsSep.Render(" · ")
	delivery := sty.Tool.StatsLine.Render(steerDelivery[kind].word)
	detail := oneLineSpace.Replace(a.taskParams().Prompt)
	if kind == steerRefused {
		detail = firstLine(a.result.Content)
	}
	line := "  " + delivery
	if detail != "" {
		line += sep + sty.Tool.ParamMain.Render(detail)
	}
	lines := []string{header, ansi.Truncate(line, width, "…")}
	if state := a.targetStateWord(); kind == steerResumed && state != "" {
		stats := formatStatsLine(sty, a.turns, a.toolCalls, a.tokens, a.cost, a.elapsed(), width)
		label := sty.Tool.StatsLine.Render(a.targetNoun() + " " + state)
		lines = append(lines, "  "+label+sep+strings.TrimPrefix(stats, "  "))
	}
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

// firstLine is s's first non-blank line, trimmed.
func firstLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return oneLineSpace.Replace(line)
		}
	}
	return ""
}

// steerDrillIn opens a steer's drill-in.
func (a *AgentToolMessageItem) steerDrillIn() tea.Cmd {
	return func() tea.Msg {
		return util.ToolDrillInMsg{ToolItem: a, Label: a.steerTitle()}
	}
}

// buildSteerDetailItems is a steer's drill-in: the full message, how it
// was delivered, and the steered subagent with its state and a row that
// opens its session.
func buildSteerDetailItems(sty *styles.Styles, steer *AgentToolMessageItem, kind steerKind, file *toolFile) []MessageItem {
	id := steer.toolCall.ID
	static := func(name, content string, style func(*styles.Styles) lipgloss.Style) MessageItem {
		return &toolDetailStaticItem{
			Versioned: list.NewVersioned(), toolFile: file, sty: sty,
			id: "steer-detail-" + name + ":" + id, content: content, indent: 2, styleFunc: style, toolCallID: id,
		}
	}
	section := func(label string) MessageItem {
		return &toolDetailSectionItem{Versioned: list.NewVersioned(), toolFile: file, sty: sty, label: label, toolCallID: id}
	}
	plain := func(*styles.Styles) lipgloss.Style { return lipgloss.NewStyle() }
	muted := func(s *styles.Styles) lipgloss.Style { return s.Tool.StatsLine }

	delivery := steerDelivery[kind].sentence
	if kind == steerRefused {
		delivery += strings.TrimSpace(steer.result.Content)
	}
	noun := steer.targetNoun()
	items := []MessageItem{
		&toolDetailHeaderItem{
			Versioned: list.NewVersioned(), toolFile: file, sty: sty,
			icon: steerIcon(sty, kind), title: steer.steerTitle(),
		},
		section("Message"),
		static("message", lineSpace.Replace(steer.taskParams().Prompt), plain),
		section("Delivery"),
		static("delivery", delivery, plain),
		section(strings.ToUpper(noun[:1]) + noun[1:]),
	}
	if target := steer.SteerTarget(); target != "" {
		return append(items, &steerTargetItem{
			Versioned: list.NewVersioned(), toolFile: file, sty: sty,
			id: id, sessionID: target, name: steer.steerTargetName(), state: steer.targetStateWord(),
		})
	}
	hint := "Its session isn't recorded on this call."
	if steer.lead {
		hint += " Open it from the Leads panel (ctrl+x)."
	}
	return append(items, static("target", steer.steerTargetName()+"\n"+hint, muted))
}

// steerTargetItem is a steer drill-in's row for the steered subagent: its
// name and state, and →, l, enter or a click to open its session.
type steerTargetItem struct {
	*list.Versioned
	*toolFile
	sty       *styles.Styles
	id        string
	sessionID string
	name      string
	state     string
	focused   bool
}

var (
	_ list.Item           = (*steerTargetItem)(nil)
	_ list.Focusable      = (*steerTargetItem)(nil)
	_ AgentDrillInHandler = (*steerTargetItem)(nil)
	_ KeyEventHandler     = (*steerTargetItem)(nil)
)

// Finished implements list.Item.
func (s *steerTargetItem) Finished() bool { return true }

// ID implements MessageItem.
func (s *steerTargetItem) ID() string { return "steer-detail-target:" + s.id }

// RawRender implements MessageItem.
func (s *steerTargetItem) RawRender(width int) string { return s.Render(width) }

// Render implements list.Item.
func (s *steerTargetItem) Render(width int) string {
	return renderDetailPrefixed(s.sty, s.focused, width, func(inner int) string {
		line := "  " + s.sty.Tool.NameNormal.Render(s.name)
		if s.state != "" {
			line += s.sty.Tool.StatsSep.Render(" · ") + s.sty.Tool.StatsLine.Render(s.state)
		}
		line += "  " + s.sty.Header.Keystroke.Render(styles.ArrowRightIcon) + " " + s.sty.Header.KeystrokeTip.Render("open")
		return ansi.Truncate(line, inner, "…")
	})
}

// SetFocused implements list.Focusable.
func (s *steerTargetItem) SetFocused(v bool) {
	if s.focused == v {
		return
	}
	s.focused = v
	s.Bump()
}

// AgentDrillIn implements AgentDrillInHandler: a click opens the session.
func (s *steerTargetItem) AgentDrillIn() string { return s.sessionID }

// AgentDrillInLabel implements AgentDrillInHandler.
func (s *steerTargetItem) AgentDrillInLabel() string { return s.name }

// HandleKeyEvent implements KeyEventHandler: →, l and enter open the
// session.
func (s *steerTargetItem) HandleKeyEvent(key tea.KeyMsg) (bool, tea.Cmd) {
	switch key.String() {
	case "right", "l", "enter":
		return true, func() tea.Msg {
			return util.AgentDrillInMsg{SessionID: s.sessionID, Label: s.name}
		}
	}
	return s.toolFile.HandleKeyEvent(key)
}
