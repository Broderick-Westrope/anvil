package model

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

const (
	// subagentSteerQueueRows is how many queued messages the footer lists
	// before summing up the rest.
	subagentSteerQueueRows = 3
	// subagentSteerFixedLines is the footer's height besides the queue and
	// the input: the address line, the hint and the help row.
	subagentSteerFixedLines = 3
)

// subagentSteerFooter is the composer's view-model. It holds the input's
// rendered lines rather than the input, whose copies share state.
type subagentSteerFooter struct {
	f       *subagentSteer
	id      subagentIdentity
	input   []string
	focused bool
	running bool
	modes   steerModeState
	// modeList is the modes the interrupt key cycles through.
	modeList []steerMode
	// lead is the subagent's lead row in the chief window, or nil.
	lead *workspace.ChiefLead
	// cancelArmed is whether one more Esc cancels the lead.
	cancelArmed bool
	// starting is whether an answer from here resumed the stopped lead,
	// which hasn't started yet, and nudged whether Enter was pressed since.
	starting bool
	nudged   bool
	queued   []agent.PendingSteer
	// selected is the ID of the selected queued message, or "".
	selected string
	tool     string
	elapsed  time.Duration
	// chief is whether the footer is in a chief window, where it shows
	// the way back out of the drill-in.
	chief bool
}

func (v subagentSteerFooter) queueRows() int {
	return min(len(v.queued), subagentSteerQueueRows+1)
}

func (v subagentSteerFooter) Lines() int {
	return subagentSteerFixedLines + v.queueRows() + len(v.input)
}

// badge is mode's badge in the input's gutter.
func (f *subagentSteer) badge(mode steerMode, focused bool) lipgloss.Style {
	t := f.com.Styles.Editor
	switch {
	case mode.kind == steerInterrupt && focused:
		return t.SteerInterruptFocused
	case mode.kind == steerInterrupt:
		return t.SteerInterruptBlurred
	case mode.kind == steerAnswer && focused:
		return t.SteerAnswerFocused
	case mode.kind == steerAnswer:
		return t.SteerAnswerBlurred
	case focused:
		return t.SteerNextFocused
	default:
		return t.SteerNextBlurred
	}
}

// staticInput is the input line drawn without the live input: a stopped
// subagent's, or one the feature hasn't synced to yet.
func (v subagentSteerFooter) staticInput(draft string) string {
	t := v.f.com.Styles
	badge := v.f.badge(v.modes.mode, false).Render()
	if !v.running {
		badge = t.Editor.SteerStopped.Render()
	}
	text, _, _ := strings.Cut(draft, "\n")
	if text == "" {
		return badge + t.Help.ShortDesc.Render(v.f.input.Placeholder)
	}
	return badge + text
}

func (v subagentSteerFooter) Render(width int) string {
	lines := make([]string, 0, v.Lines())
	lines = append(lines, v.addressLine(width))
	lines = append(lines, v.queueLines(width)...)
	for _, line := range v.input {
		// The input pads its lines to the main area's width, so what's
		// cut is padding and needs no ellipsis.
		lines = append(lines, ansi.Truncate(line, width, ""))
	}
	lines = append(lines, ansi.Truncate(v.hint(), width, "…"), v.helpRow(width))
	return strings.Join(lines, "\n")
}

// addressLine says who the composer addresses and what it's doing:
// "Message  fixer  Add rollback ──── ● running 4m12s · on Bash".
func (v subagentSteerFooter) addressLine(width int) string {
	t := v.f.com.Styles
	muted := t.Help.ShortDesc
	left := " " + muted.Render("Message") + " " + t.Tool.AgentTaskTag.UnsetMarginLeft().Render(v.id.kind) + " "
	status := t.Editor.SteerStoppedIcon.Render() + muted.Render(" stopped")
	if v.running {
		desc := "running"
		if v.elapsed > 0 {
			desc += " " + common.FormatDuration(v.elapsed)
		}
		if v.tool != "" {
			desc += " · on " + v.tool
		}
		status = t.Editor.SteerRunningIcon.Render() + muted.Render(" "+desc)
	}
	// A space either side of the rule.
	room := width - lipgloss.Width(left) - lipgloss.Width(status) - 2
	title := ansi.Truncate(v.id.title, max(0, room-1), "…")
	line := left + t.Tool.ResultItemName.Render(title)
	if rule := room - lipgloss.Width(title); rule > 0 {
		line += " " + t.Section.Line.Render(strings.Repeat("─", rule)) + " "
	} else {
		line += "  "
	}
	return ansi.Truncate(line+status, width, "…")
}

// queueLines lists the messages waiting for the subagent's next step, in
// the order it reads them. The user's next-step messages are numbered.
func (v subagentSteerFooter) queueLines(width int) []string {
	t := v.f.com.Styles.Editor
	// The rows shown start late enough to include the selected one.
	start := 0
	if i := slices.IndexFunc(v.queued, func(q agent.PendingSteer) bool { return q.ID == v.selected }); i >= subagentSteerQueueRows {
		start = i - subagentSteerQueueRows + 1
	}
	var lines []string
	n := 0
	for i, q := range v.queued {
		if q.From == agent.SteerFromUser && !q.Interrupt {
			n++
		}
		if i < start || i >= start+subagentSteerQueueRows {
			continue
		}
		text, _, _ := strings.Cut(q.Text, "\n")
		row := queueMark(q, n) + "  " + queueSource(q) + text
		line := "    " + t.SteerQueued.Render(row)
		if q.ID == v.selected {
			line = "  › " + t.SteerQueuedSelected.Render(row)
		}
		lines = append(lines, ansi.Truncate(line, width, "…"))
	}
	if more := len(v.queued) - subagentSteerQueueRows; more > 0 {
		lines = append(lines, "    "+t.SteerQueued.Render(fmt.Sprintf("+%d more", more)))
	}
	return lines
}

// queueMark is a queued row's glyph: its number among the user's
// next-step messages, or what kind of row it is.
func queueMark(q agent.PendingSteer, n int) string {
	switch {
	case q.From != agent.SteerFromUser:
		return "◌  "
	case q.Interrupt:
		return "!  "
	default:
		return fmt.Sprintf("◌ %d", n)
	}
}

// queueSource names who queued a row the user can't take back.
func queueSource(q agent.PendingSteer) string {
	switch q.From {
	case agent.SteerFromChief:
		return "(from chief) "
	case agent.SteerFromUserAnswer:
		return "(your answer) "
	default:
		return ""
	}
}

// hint says what sending will do, or who can resume a stopped subagent.
func (v subagentSteerFooter) hint() string {
	t := v.f.com.Styles.Editor
	switch {
	case v.cancelArmed:
		return t.SteerHintInterrupt.Render("  ↳ Esc again cancels this lead")
	case v.modes.mode.kind == steerAnswer:
		return t.SteerHintAnswer.Render(v.answerHint())
	case v.modes.lost != 0:
		return t.SteerHintInterrupt.Render(fmt.Sprintf("  ↳ q%d was answered; this will go as a message", v.modes.lost))
	case !v.running && v.nudged:
		return t.SteerHintInterrupt.Render("  ↳ The lead is starting; send again in a moment. Your message is kept.")
	case !v.running && v.starting:
		return t.SteerHint.Render("  ↳ The lead is starting; send again in a moment.")
	case !v.running && v.lead != nil:
		return t.SteerHint.Render(fmt.Sprintf("  ↳ Stopped. Enter sends it to the chief as \"About %s: …\"", v.lead.Handle))
	case !v.running:
		return t.SteerHint.Render("  ↳ Stopped. Its parent resumes it.")
	}
	if v.modes.mode.kind == steerInterrupt {
		step := "its current step"
		if v.tool != "" {
			step = "the running " + v.tool + " call"
		}
		return t.SteerHintInterrupt.Render("  ↳ cuts off " + step + " and continues with your message")
	}
	hint := "  ↳ arrives at its next step"
	if v.tool != "" {
		hint += ", after the current " + v.tool + " call"
	}
	return t.SteerHint.Render(hint)
}

// answerHint names the question an answer goes to, and its first line.
func (v subagentSteerFooter) answerHint() string {
	id := v.modes.mode.question
	hint := fmt.Sprintf("  ↳ answers q%d", id)
	if v.lead != nil {
		if i := slices.IndexFunc(v.lead.Questions, func(q session.LeadQuestion) bool { return q.ID == id }); i >= 0 {
			first, _, _ := strings.Cut(strings.TrimSpace(v.lead.Questions[i].Body), "\n")
			hint += ": " + first
		}
	}
	if !v.running {
		hint += " (resumes the lead)"
	}
	return hint
}

// helpRow is the keys that work here, drawn like the main help row.
func (v subagentSteerFooter) helpRow(width int) string {
	k := v.f.keys
	var binds []key.Binding
	switch {
	case !v.running && v.lead == nil:
	case !v.focused && !v.running:
		binds = []key.Binding{k.Focus}
	case !v.focused:
		binds = []key.Binding{k.Focus, relabel(k.Cancel, "cancel "+v.id.kind)}
	case v.selected != "":
		binds = []key.Binding{relabel(k.Send, "take back"), k.Remove, k.Down}
	default:
		binds = []key.Binding{relabel(k.Send, v.sendHelp())}
		if len(v.modeList) > 1 {
			binds = append(binds, relabel(k.Interrupt, v.cycleHelp()))
		}
		binds = append(binds, k.Newline)
		if len(ownSteerIDs(v.queued)) > 0 {
			binds = append(binds, k.Up)
		}
		binds = append(binds, relabel(k.Focus, "chat"), relabel(k.Cancel, "leave"))
	}
	if v.chief && !v.focused {
		binds = append(binds, k.Back)
	}
	if len(binds) == 0 {
		return ""
	}
	style := v.f.com.Styles.Status.Help
	h := help.New()
	h.Styles = v.f.com.Styles.Help
	h.SetWidth(max(0, width-style.GetHorizontalPadding()))
	return ansi.Truncate(style.Render(h.ShortHelpView(binds)), width, "")
}

// sendHelp is what Enter does in the shown mode.
func (v subagentSteerFooter) sendHelp() string {
	switch {
	case v.modes.mode.kind == steerAnswer:
		return "answer"
	case v.modes.mode.kind == steerInterrupt:
		return "interrupt"
	case !v.running:
		return "send to chief"
	default:
		return "send"
	}
}

// cycleHelp names the mode the interrupt key moves to.
func (v subagentSteerFooter) cycleHelp() string {
	i := slices.Index(v.modeList, v.modes.mode)
	next := v.modeList[(i+1)%len(v.modeList)]
	switch next.kind {
	case steerAnswer:
		return fmt.Sprintf("answer q%d", next.question)
	case steerInterrupt:
		return "interrupt"
	default:
		return "next step"
	}
}

func relabel(b key.Binding, desc string) key.Binding {
	b.SetHelp(b.Help().Key, desc)
	return b
}
