package chat

import (
	"fmt"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// gapThreshold is the silence before a user message that earns a gap rule.
const gapThreshold = 30 * time.Minute

// promptStampGap is the least space kept between a prompt's first line and
// its timestamp.
const promptStampGap = 2

// Timeline tracks when a chat's latest message ended, so a user message sent
// long after it is shown below a gap rule. The zero value is ready to use.
type Timeline struct {
	last time.Time
}

// Track returns the gap rule to show before msg, or nil when it needs none,
// and records msg. Only user-role messages get a rule. Labels use now's time
// zone.
func (t *Timeline) Track(sty *styles.Styles, msg *message.Message, now time.Time) MessageItem {
	var rule MessageItem
	if msg.Role == message.User && msg.CreatedAt > 0 && !t.last.IsZero() {
		if label, ok := gapLabel(t.last, time.Unix(msg.CreatedAt, 0).In(now.Location()), now); ok {
			rule = newGapRuleItem(sty, msg.ID, label)
		}
	}
	t.Observe(msg)
	return rule
}

// Observe records msg's end without placing a rule, for updates to messages
// the chat already shows.
func (t *Timeline) Observe(msg *message.Message) {
	if end := messageEnd(msg); end.After(t.last) {
		t.last = end
	}
}

// Merge takes on o's latest message when it ended later.
func (t *Timeline) Merge(o Timeline) {
	if o.last.After(t.last) {
		t.last = o.last
	}
}

// messageEnd is when msg finished, else when it was last updated, else when
// it was created; zero when it carries no time. A prompt's update time is
// skipped: the database stamps it on any later write to the row, so it can
// be long after the prompt was sent.
func messageEnd(msg *message.Message) time.Time {
	end := msg.CreatedAt
	if msg.Role != message.User && msg.UpdatedAt > end {
		end = msg.UpdatedAt
	}
	if f := msg.FinishPart(); f != nil && f.Time > 0 {
		end = f.Time
	}
	if end <= 0 {
		return time.Time{}
	}
	return time.Unix(end, 0)
}

// gapLabel describes the silence between prev and next in next's time zone,
// or reports false when it is shorter than gapThreshold.
func gapLabel(prev, next, now time.Time) (string, bool) {
	gap := next.Sub(prev)
	if gap < gapThreshold {
		return "", false
	}
	if gap < time.Hour {
		return fmt.Sprintf("%d min later", int(gap/time.Minute)), true
	}
	days := calendarDays(prev, next)
	if days == 0 {
		return fmt.Sprintf("%d h later", int(gap/time.Hour)), true
	}
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	layout := "Mon 2 Jan"
	if next.Year() != now.In(next.Location()).Year() {
		layout = "Mon 2 Jan 2006"
	}
	return fmt.Sprintf("%d %s later · %s", days, unit, next.Format(layout)), true
}

// promptStamp is the time shown on a prompt sent at at, as seen at now in
// now's time zone.
func promptStamp(at, now time.Time) string {
	at = at.In(now.Location())
	days := calendarDays(at, now)
	switch {
	case days == 0:
		return at.Format("15:04")
	case days > 0 && days <= 6:
		return at.Format("Mon 15:04")
	case at.Year() == now.Year():
		return at.Format("2 Jan 15:04")
	default:
		return at.Format("2 Jan 2006 15:04")
	}
}

// calendarDays counts the midnights from from to to in to's time zone.
func calendarDays(from, to time.Time) int {
	y1, m1, d1 := from.In(to.Location()).Date()
	y2, m2, d2 := to.Date()
	start := time.Date(y1, m1, d1, 0, 0, 0, 0, time.UTC)
	end := time.Date(y2, m2, d2, 0, 0, 0, 0, time.UTC)
	return int(end.Sub(start) / (24 * time.Hour))
}

// GapRuleID is the ID of the gap rule shown before the message messageID.
func GapRuleID(messageID string) string {
	return messageID + ":gap"
}

// gapRuleItem is a full-width rule with a centred label marking a long gap
// before a message. It is neither focusable nor highlightable, so selection,
// copy and drill-in pass over it.
type gapRuleItem struct {
	*list.Versioned
	*cachedMessageItem

	id    string
	label string
	sty   *styles.Styles
}

func newGapRuleItem(sty *styles.Styles, messageID, label string) *gapRuleItem {
	return &gapRuleItem{
		Versioned:         list.NewVersioned(),
		cachedMessageItem: &cachedMessageItem{},
		id:                GapRuleID(messageID),
		label:             label,
		sty:               sty,
	}
}

// ID implements MessageItem.
func (g *gapRuleItem) ID() string {
	return g.id
}

// Finished implements list.Item. The label is fixed at construction.
func (g *gapRuleItem) Finished() bool {
	return true
}

// Render implements list.Item.
func (g *gapRuleItem) Render(width int) string {
	return g.RawRender(width)
}

// RawRender implements MessageItem.
func (g *gapRuleItem) RawRender(width int) string {
	if content, _, ok := g.getCachedRender(width); ok {
		return content
	}
	content := g.render(width)
	g.setCachedRender(content, width, 1)
	return content
}

func (g *gapRuleItem) render(width int) string {
	label := " " + g.label + " "
	labelWidth := ansi.StringWidth(label)
	if width < labelWidth+2 {
		return g.sty.Messages.GapRuleLabel.Render(ansi.Truncate(g.label, max(width, 0), "…"))
	}
	left := (width - labelWidth) / 2
	right := width - labelWidth - left
	line := g.sty.Messages.GapRuleLine
	return line.Render(strings.Repeat(styles.SectionSeparator, left)) +
		g.sty.Messages.GapRuleLabel.Render(label) +
		line.Render(strings.Repeat(styles.SectionSeparator, right))
}
