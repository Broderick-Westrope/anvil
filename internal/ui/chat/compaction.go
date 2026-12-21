package chat

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// CompactionItem shows a compaction: one line while its summary is being
// written, and once finished a fold, "Context compacted: 631k → 58k, 14:32",
// that opens to the summary. It always starts a turn of its own.
type CompactionItem struct {
	*AssistantMessageItem
	expanded     bool
	summaryWidth int
	summaryOut   string
}

var (
	_ Expandable      = (*CompactionItem)(nil)
	_ KeyEventHandler = (*CompactionItem)(nil)
)

func newCompactionItem(sty *styles.Styles, msg *message.Message) *CompactionItem {
	return &CompactionItem{AssistantMessageItem: NewAssistantMessageItem(sty, msg).(*AssistantMessageItem)}
}

// HasInfoFooter reports whether msg, an assistant message, gets the footer
// naming its model and duration: one that ended its turn, unless it's a
// compaction, whose own line says when it happened.
func HasInfoFooter(msg *message.Message) bool {
	finish := msg.FinishPart()
	return finish != nil && finish.Reason == message.FinishReasonEndTurn && msg.MessageType != message.MessageTypeCompaction
}

func (c *CompactionItem) compaction() (message.CompactionContent, bool) {
	for _, part := range c.message.Parts {
		if content, ok := part.(message.CompactionContent); ok {
			return content, true
		}
	}
	return message.CompactionContent{}, false
}

// HandleMouseClick implements MouseClickable: a click on a finished
// compaction opens or closes it. It reports false, since the inherited
// thinking drill-in would otherwise take the click.
func (c *CompactionItem) HandleMouseClick(btn ansi.MouseButton, _, _ int) bool {
	if btn == ansi.MouseLeft {
		c.ToggleExpanded()
	}
	return false
}

func (c *CompactionItem) SetMessage(msg *message.Message) {
	c.summaryOut = ""
	c.AssistantMessageItem.SetMessage(msg)
}

func (c *CompactionItem) ToggleExpanded() bool {
	if _, ok := c.compaction(); !ok {
		return false
	}
	c.expanded = !c.expanded
	c.Bump()
	return c.expanded
}

func (c *CompactionItem) HandleKeyEvent(key tea.KeyMsg) (bool, tea.Cmd) {
	content, ok := c.compaction()
	if k := key.String(); ok && (k == "c" || k == "y") {
		return true, common.CopyToClipboard(content.Summary, "Summary copied to clipboard")
	}
	return c.AssistantMessageItem.HandleKeyEvent(key)
}

func (c *CompactionItem) SelectionSource() string {
	if content, ok := c.compaction(); ok {
		return strings.TrimSpace(content.Summary)
	}
	return c.AssistantMessageItem.SelectionSource()
}

func (c *CompactionItem) RawRender(width int) string {
	content, ok := c.compaction()
	if !ok && c.message.IsFinished() {
		return c.AssistantMessageItem.RawRender(width)
	}
	if !ok {
		cappedWidth := cappedMessageWidth(width)
		return c.renderHighlighted(c.sty.Messages.TurnSummary.Render("Compacting context…"), cappedWidth, 1)
	}
	cappedWidth := cappedMessageWidth(width)
	out := c.line(content, cappedWidth)
	if c.expanded {
		out += "\n\n" + c.summary(content.Summary, cappedWidth)
	}
	return c.renderHighlighted(out, cappedWidth, lipgloss.Height(out))
}

func (c *CompactionItem) Render(width int) string {
	if _, ok := c.compaction(); !ok && c.message.IsFinished() {
		return c.AssistantMessageItem.Render(width)
	}
	prefix := assistantPrefix(c.sty, c.focused)
	lines := strings.Split(c.RawRender(width), "\n")
	for i, line := range lines {
		lines[i] = prefix + line
	}
	return strings.Join(lines, "\n")
}

func (c *CompactionItem) line(content message.CompactionContent, width int) string {
	glyph := TurnFoldedIcon
	if c.expanded {
		glyph = TurnExpandedIcon
	}
	size := compactTokens(content.TokensBefore)
	if content.TokensAfter > 0 {
		size += " → " + compactTokens(content.TokensAfter)
	}
	text := fmt.Sprintf("%s Context compacted: %s, %s", glyph, size, compactionTime(time.Unix(c.message.CreatedAt, 0), time.Now()))
	return c.sty.Messages.TurnSummary.Render(ansi.Truncate(text, width, "…"))
}

func (c *CompactionItem) summary(text string, width int) string {
	if c.summaryOut == "" || c.summaryWidth != width {
		renderer := common.MarkdownRenderer(c.sty, width)
		mu := common.LockMarkdownRenderer(renderer)
		mu.Lock()
		rendered, err := renderer.Render(text)
		mu.Unlock()
		if err != nil {
			rendered = text
		}
		c.summaryOut = strings.TrimSpace(rendered)
		c.summaryWidth = width
	}
	return c.summaryOut
}

func compactTokens(tokens int) string {
	switch {
	case tokens >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(tokens)/1_000_000)
	case tokens >= 1000:
		return fmt.Sprintf("%dk", (tokens+500)/1000)
	}
	return fmt.Sprintf("%d", tokens)
}

func compactionTime(at, now time.Time) string {
	if y, m, d := at.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return at.Format("15:04")
	}
	return at.Format("2 Jan 15:04")
}
