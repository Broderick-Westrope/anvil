package chat

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// Turn summary glyphs, for a folded and an expanded turn.
const (
	TurnFoldedIcon   = "▸"
	TurnExpandedIcon = "▾"
)

// TurnSummaryItem is the line a turn's folded actions collapse into, under
// the turn's reply, or in place of a silent wake: what they were and how
// long the turn took. When the
// reply's model footer would follow it, it shows the footer too, so a
// finished turn gains no line.
//
// Its counts follow the folded items' versions, so a background task that
// finishes after the turn changes the line without the chat refolding.
type TurnSummaryItem struct {
	*list.Versioned
	*highlightableMessageItem
	*focusableMessageItem

	sty      *styles.Styles
	key      string
	expanded bool
	// folded are the items the turn folds; turn is every item in it.
	folded []MessageItem
	turn   []MessageItem
	// footer is the reply's model footer the line shows, or nil.
	footer *AssistantInfoItem
	// foldedVersions are folded's versions when counts and duration were
	// last taken.
	foldedVersions []uint64
	counts         turnCounts
	duration       time.Duration
}

// NewTurnSummaryItem creates the summary of the turn whose first item has
// the ID key.
func NewTurnSummaryItem(sty *styles.Styles, key string) *TurnSummaryItem {
	v := list.NewVersioned()
	return &TurnSummaryItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		focusableMessageItem:     newFocusableMessageItem(v),
		sty:                      sty,
		key:                      key,
	}
}

// turnSummarySuffix ends a summary line's ID, after its turn's key.
const turnSummarySuffix = ":turn-summary"

// ID implements MessageItem.
func (s *TurnSummaryItem) ID() string { return s.key + turnSummarySuffix }

// TurnKeyOfSummaryID is the turn key in a summary line's ID, or false for
// any other ID.
func TurnKeyOfSummaryID(id string) (string, bool) {
	return strings.CutSuffix(id, turnSummarySuffix)
}

// Key is the ID of the turn's first item.
func (s *TurnSummaryItem) Key() string { return s.key }

// Expanded reports whether the turn's folded items are shown.
func (s *TurnSummaryItem) Expanded() bool { return s.expanded }

// SetTurn sets what the line summarises: the folded items, every item in
// the turn, the reply's footer to show (nil for none) and whether the turn
// is expanded.
func (s *TurnSummaryItem) SetTurn(folded, turn []MessageItem, footer MessageItem, expanded bool) {
	info, _ := footer.(*AssistantInfoItem)
	same := s.expanded == expanded && s.footer == info && slices.Equal(s.folded, folded) && slices.Equal(s.turn, turn)
	s.folded, s.turn, s.footer, s.expanded = folded, turn, info, expanded
	if s.recount() || !same {
		s.Bump()
	}
}

// recount takes the counts and the duration again, and reports whether
// they changed.
func (s *TurnSummaryItem) recount() bool {
	s.foldedVersions = s.foldedVersions[:0]
	for _, item := range s.folded {
		s.foldedVersions = append(s.foldedVersions, item.Version())
	}
	counts, duration := countFolded(s.folded), turnDuration(s.turn)
	if s.silent() {
		counts.updates, counts.leads = countUpdates(s.folded)
	}
	if counts == s.counts && duration == s.duration {
		return false
	}
	s.counts, s.duration = counts, duration
	return true
}

// silent reports whether the line folds its whole turn, notice included:
// a wake that wrote nothing.
func (s *TurnSummaryItem) silent() bool {
	return len(s.folded) > 0 && len(s.turn) > 0 && s.folded[0] == s.turn[0]
}

// foldedChanged reports whether a folded item changed since the counts
// were taken.
func (s *TurnSummaryItem) foldedChanged() bool {
	for i, item := range s.folded {
		if item.Version() != s.foldedVersions[i] {
			return true
		}
	}
	return false
}

// Footer is the model footer the line shows, or nil.
func (s *TurnSummaryItem) Footer() MessageItem {
	if s.footer == nil {
		return nil
	}
	return s.footer
}

// Version implements list.Item. It moves when a folded item changes what
// the line counts. The duration is taken again then and on each SetTurn,
// so a running turn's duration moves as its rows finish and as it refolds.
func (s *TurnSummaryItem) Version() uint64 {
	s.follow()
	return s.Versioned.Version()
}

// follow takes the counts again when a folded item changed.
func (s *TurnSummaryItem) follow() {
	if s.foldedChanged() && s.recount() {
		s.Bump()
	}
}

// Finished implements list.Item. The counts can change after the turn
// ends, so the line is never frozen.
func (s *TurnSummaryItem) Finished() bool { return false }

// SelectionSource implements [list.SourceSelectable].
func (s *TurnSummaryItem) SelectionSource() string {
	return ansi.Strip(s.content(1 << 16))
}

// RawRender implements MessageItem.
func (s *TurnSummaryItem) RawRender(width int) string {
	itemWidth := width - MessageLeftPaddingTotal
	return s.renderHighlighted(s.content(itemWidth), itemWidth, 1)
}

// Render implements MessageItem.
func (s *TurnSummaryItem) Render(width int) string {
	prefix := s.sty.Messages.ToolCallBlurred.Render()
	if s.focused {
		prefix = s.sty.Messages.ToolCallFocused.Render()
	}
	return prefix + s.RawRender(width)
}

// content is the line: the footer and the counts, or the glyph, the counts
// and the duration.
func (s *TurnSummaryItem) content(width int) string {
	s.follow()
	sep := s.sty.Messages.TurnSummary.Render(" · ")
	parts := s.counts.parts(s.sty)
	glyph := s.sty.Messages.TurnSummary.Render(TurnFoldedIcon)
	if s.expanded {
		glyph = s.sty.Messages.TurnSummary.Render(TurnExpandedIcon)
	}
	if s.footer != nil {
		if text := s.footer.footerText(); text != "" {
			line := strings.Join(append([]string{text}, parts...), sep) + " " + glyph
			return common.Section(s.sty, ansi.Truncate(line, width, "…"), width)
		}
	}
	if s.duration > 0 {
		parts = append(parts, s.sty.Messages.TurnSummary.Render(s.duration.String()))
	}
	return ansi.Truncate(glyph+" "+strings.Join(parts, sep), width, "…")
}

// turnCounts is what a turn's folded items were. updates counts the
// entries of a silent wake's notices, and leads says they were a chief's.
type turnCounts struct {
	updates, tools, agents, hooks, running, failed, blocked int
	leads                                                   bool
}

// countFolded counts items: tool rows, agent rows (task and agentic_fetch
// calls), the hooks that executed on them, and how many are still running,
// failed or were blocked by a hook. A blocked call counts only as blocked.
func countFolded(items []MessageItem) turnCounts {
	var c turnCounts
	for _, item := range items {
		tool, ok := item.(ToolMessageItem)
		if !ok {
			continue
		}
		switch tool.ToolCall().Name {
		case agent.TaskToolName, tools.AgenticFetchToolName:
			c.agents++
		default:
			c.tools++
		}
		var hooks HookOutcomes
		if r, ok := item.(interface{ Result() *message.ToolResult }); ok && r.Result() != nil {
			hooks = HookOutcomesOf(r.Result().Metadata)
		}
		c.hooks += hooks.Executed
		switch {
		case toolRunning(tool):
			c.running++
		case hooks.Blocked:
			c.blocked++
		case toolFailed(tool):
			c.failed++
		}
	}
	return c
}

// countUpdates counts the entries in items' notices, leaving out the
// riders that echo the user's own answers and messages, and reports
// whether any notice was a chief's, whose updates come from leads.
func countUpdates(items []MessageItem) (updates int, leads bool) {
	for _, item := range items {
		notice, ok := item.(*JobEventMessageItem)
		if !ok {
			continue
		}
		leads = leads || notice.leads
		for _, line := range noticeBody(notice.message.Content().Text) {
			if strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "- You ") {
				updates++
			}
		}
	}
	return updates, leads
}

// toolRunning reports whether tool is still running, so a folded row's
// spinner isn't lost: a background task call while its child runs, any
// other call while its input streams or its step runs it.
func toolRunning(tool ToolMessageItem) bool {
	if a, ok := tool.(*AgentToolMessageItem); ok && a.backgroundCall() {
		return a.BackgroundRunning()
	}
	if a, ok := tool.(Animatable); ok && a.Spinning() {
		return true
	}
	step, ok := tool.(interface{ stepInFlight() bool })
	return ok && step.stepInFlight()
}

// toolFailed reports whether tool failed: a background task call by how
// its child ended, any other call by its result.
func toolFailed(tool ToolMessageItem) bool {
	if a, ok := tool.(*AgentToolMessageItem); ok {
		if status, _, background := a.backgroundEnd(); background {
			return status == ToolStatusError
		}
	}
	return tool.Status() == ToolStatusError
}

// parts are the line's counts, leaving out the zero ones. A fold with no
// rows to count holds only earlier text, and says so, so the line never
// shows a bare glyph.
func (c turnCounts) parts(sty *styles.Styles) []string {
	plain, failure := sty.Messages.TurnSummary, sty.Messages.TurnSummaryError
	var parts []string
	if c.updates > 0 {
		kind := "background"
		if c.leads {
			kind = "lead"
		}
		noun := "updates"
		if c.updates == 1 {
			noun = "update"
		}
		parts = append(parts, plain.Render(fmt.Sprintf("handled %d %s %s", c.updates, kind, noun)))
	}
	for _, p := range []struct {
		n         int
		one, many string
		style     func(...string) string
	}{
		{c.tools, "tool", "tools", plain.Render},
		{c.agents, "agent", "agents", plain.Render},
		{c.hooks, "hook", "hooks", plain.Render},
		{c.running, "running", "running", plain.Render},
		{c.failed, "failed", "failed", failure.Render},
		{c.blocked, "blocked", "blocked", failure.Render},
	} {
		if p.n == 0 {
			continue
		}
		label := p.many
		if p.n == 1 {
			label = p.one
		}
		parts = append(parts, p.style(fmt.Sprintf("%d %s", p.n, label)))
	}
	if len(parts) == 0 {
		parts = append(parts, plain.Render("earlier text"))
	}
	return parts
}

// turnDuration is how long the turn ran: from its first item to the latest
// finish of any item in it, in whole seconds, or zero when unknown.
func turnDuration(items []MessageItem) time.Duration {
	var start, end time.Time
	for _, item := range items {
		begun, finished := itemTimes(item)
		if start.IsZero() {
			start = begun
		}
		if finished.After(end) {
			end = finished
		}
	}
	if start.IsZero() || !end.After(start) {
		return 0
	}
	return end.Sub(start).Truncate(time.Second)
}

// itemTimes is when item began and finished, each zero when unknown.
func itemTimes(item MessageItem) (begun, finished time.Time) {
	unix := func(sec int64) time.Time {
		if sec == 0 {
			return time.Time{}
		}
		return time.Unix(sec, 0)
	}
	switch item := item.(type) {
	case *UserMessageItem:
		return unix(item.message.CreatedAt), time.Time{}
	case *JobEventMessageItem:
		return unix(item.message.CreatedAt), time.Time{}
	case *WorkflowTurnMessageItem:
		return unix(item.message.CreatedAt), time.Time{}
	case *AgentToolMessageItem:
		return time.Time{}, item.finishedAt
	case ToolMessageItem:
		// A result without a finish time reads as 1970, which is never the
		// latest finish.
		if r, ok := item.(interface{ Result() *message.ToolResult }); ok && r.Result() != nil {
			return time.Time{}, time.UnixMilli(r.Result().FinishedAt)
		}
	}
	if msg := assistantMessageOf(item); msg != nil {
		if finish := msg.FinishPart(); finish != nil {
			return unix(msg.CreatedAt), unix(finish.Time)
		}
		return unix(msg.CreatedAt), time.Time{}
	}
	return time.Time{}, time.Time{}
}
