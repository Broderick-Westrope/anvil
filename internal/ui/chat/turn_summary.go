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
// the turn's reply: what they were and how long the turn took. When the
// reply's model footer would follow it, it shows the footer too, so a
// finished turn gains no line.
//
// It counts from the items it summarises each time it renders, so its
// version follows theirs: a background task that finishes after the turn
// changes the line without the chat refolding.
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
	// memberVersions is the sum of turn's versions when last checked.
	memberVersions uint64
}

var _ Expandable = (*TurnSummaryItem)(nil)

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

// ID implements MessageItem.
func (s *TurnSummaryItem) ID() string { return s.key + ":turn-summary" }

// Key is the ID of the turn's first item.
func (s *TurnSummaryItem) Key() string { return s.key }

// Expanded reports whether the turn's folded items are shown.
func (s *TurnSummaryItem) Expanded() bool { return s.expanded }

// ToggleExpanded implements Expandable. The chat decides what the turn
// shows; this only flips the glyph.
func (s *TurnSummaryItem) ToggleExpanded() bool {
	s.expanded = !s.expanded
	s.Bump()
	return s.expanded
}

// SetTurn sets what the line summarises: the folded items, every item in
// the turn, the reply's footer to show (nil for none) and whether the turn
// is expanded.
func (s *TurnSummaryItem) SetTurn(folded, turn []MessageItem, footer MessageItem, expanded bool) {
	info, _ := footer.(*AssistantInfoItem)
	if s.expanded == expanded && s.footer == info && slices.Equal(s.folded, folded) && slices.Equal(s.turn, turn) {
		return
	}
	s.folded = folded
	s.turn = turn
	s.footer = info
	s.expanded = expanded
	s.Bump()
}

// Footer is the model footer the line shows, or nil.
func (s *TurnSummaryItem) Footer() MessageItem {
	if s.footer == nil {
		return nil
	}
	return s.footer
}

// Version implements list.Item. It moves whenever an item in the turn
// changes, since the counts and the duration come from them.
func (s *TurnSummaryItem) Version() uint64 {
	var sum uint64
	for _, item := range s.turn {
		sum += item.Version()
	}
	if sum != s.memberVersions {
		s.memberVersions = sum
		s.Bump()
	}
	return s.Versioned.Version()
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
	sep := s.sty.Messages.TurnSummary.Render(" · ")
	parts := countFolded(s.folded).parts(s.sty)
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
	if d := turnDuration(s.turn); d > 0 {
		parts = append(parts, s.sty.Messages.TurnSummary.Render(d.String()))
	}
	return ansi.Truncate(glyph+" "+strings.Join(parts, sep), width, "…")
}

// turnCounts is what a turn's folded items were.
type turnCounts struct {
	tools, agents, hooks, failed, blocked, messages int
}

// countFolded counts items: tool rows, agent rows (task and agentic_fetch
// calls), the hooks that executed on them, and how many failed or were
// blocked by a hook. A blocked call counts only as blocked.
func countFolded(items []MessageItem) turnCounts {
	var c turnCounts
	for _, item := range items {
		tool, ok := item.(ToolMessageItem)
		if !ok {
			c.messages++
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
		case hooks.Blocked:
			c.blocked++
		case toolFailed(tool):
			c.failed++
		}
	}
	return c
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

// parts are the line's counts, leaving out the zero ones. A fold of only
// earlier text says so, so the line never shows a bare glyph.
func (c turnCounts) parts(sty *styles.Styles) []string {
	plain, failure := sty.Messages.TurnSummary, sty.Messages.TurnSummaryError
	var parts []string
	for _, p := range []struct {
		n         int
		one, many string
		style     func(...string) string
	}{
		{c.tools, "tool", "tools", plain.Render},
		{c.agents, "agent", "agents", plain.Render},
		{c.hooks, "hook", "hooks", plain.Render},
		{c.failed, "failed", "failed", failure.Render},
		{c.blocked, "blocked", "blocked", failure.Render},
	} {
		switch {
		case p.n == 1:
			parts = append(parts, p.style("1 "+p.one))
		case p.n > 1:
			parts = append(parts, p.style(fmt.Sprintf("%d %s", p.n, p.many)))
		}
	}
	if len(parts) == 0 && c.messages > 0 {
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
		if r, ok := item.(interface{ Result() *message.ToolResult }); ok && r.Result() != nil && r.Result().FinishedAt != 0 {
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
