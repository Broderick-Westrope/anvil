package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// timelineZone is a fixed zone so calendar days don't depend on the machine.
var timelineZone = time.FixedZone("AEST", 10*60*60)

func at(year int, month time.Month, day, hour, minute, sec int) time.Time {
	return time.Date(year, month, day, hour, minute, sec, 0, timelineZone)
}

func TestGapLabel(t *testing.T) {
	t.Parallel()

	now := at(2026, time.December, 8, 12, 0, 0)
	base := at(2026, time.December, 7, 10, 0, 0)
	tests := map[string]struct {
		prev, next time.Time
		want       string
	}{
		"just under the threshold": {prev: base, next: base.Add(29*time.Minute + 59*time.Second)},
		"before the previous":      {prev: base, next: base.Add(-time.Hour)},
		"at the threshold":         {prev: base, next: base.Add(30 * time.Minute), want: "30 min later"},
		"minutes floor":            {prev: base, next: base.Add(47*time.Minute + 59*time.Second), want: "47 min later"},
		"just under an hour":       {prev: base, next: base.Add(time.Hour - time.Second), want: "59 min later"},
		"an hour":                  {prev: base, next: base.Add(time.Hour), want: "1 h later"},
		"hours floor":              {prev: base, next: base.Add(3*time.Hour + 59*time.Minute), want: "3 h later"},
		"latest the same day":      {prev: at(2026, time.December, 7, 0, 0, 0), next: at(2026, time.December, 7, 23, 59, 59), want: "23 h later"},
		"minutes across midnight": {
			prev: at(2026, time.December, 6, 23, 50, 0),
			next: at(2026, time.December, 7, 0, 35, 0),
			want: "45 min later",
		},
		"hours across midnight": {
			prev: at(2026, time.December, 6, 23, 0, 0),
			next: at(2026, time.December, 7, 1, 0, 0),
			want: "1 day later · Mon 7 Dec",
		},
		"calendar days not elapsed days": {
			prev: at(2026, time.December, 4, 22, 0, 0),
			next: at(2026, time.December, 6, 9, 0, 0),
			want: "2 days later · Sun 6 Dec",
		},
		"another year than now": {
			prev: at(2024, time.December, 30, 9, 0, 0),
			next: at(2025, time.January, 2, 9, 0, 0),
			want: "3 days later · Thu 2 Jan 2025",
		},
		"crossing into now's year": {
			prev: at(2025, time.December, 31, 9, 0, 0),
			next: at(2026, time.January, 1, 9, 0, 0),
			want: "1 day later · Thu 1 Jan",
		},
		"prev in another zone": {
			prev: time.Date(2026, time.December, 6, 20, 0, 0, 0, time.UTC),
			next: at(2026, time.December, 7, 10, 0, 0),
			want: "4 h later",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := gapLabel(tc.prev, tc.next, now)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.want != "", ok)
		})
	}
}

func TestPromptStamp(t *testing.T) {
	t.Parallel()

	now := at(2026, time.December, 7, 15, 0, 0)
	tests := map[string]struct {
		at   time.Time
		want string
	}{
		"today":          {at: at(2026, time.December, 7, 14, 2, 0), want: "14:02"},
		"start of today": {at: at(2026, time.December, 7, 0, 0, 0), want: "00:00"},
		"yesterday":      {at: at(2026, time.December, 6, 23, 59, 0), want: "Sun 23:59"},
		"six days ago":   {at: at(2026, time.December, 1, 14, 2, 0), want: "Tue 14:02"},
		"seven days ago": {at: at(2026, time.November, 30, 14, 2, 0), want: "30 Nov 14:02"},
		"another year":   {at: at(2025, time.December, 4, 14, 2, 0), want: "4 Dec 2025 14:02"},
		"later than now": {at: at(2026, time.December, 8, 9, 0, 0), want: "8 Dec 09:00"},
		"converted to now's zone": {
			at:   time.Date(2026, time.December, 6, 20, 0, 0, 0, time.UTC),
			want: "06:00",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, promptStamp(tc.at, now))
		})
	}
}

func timelineMsg(id string, role message.MessageRole, created time.Time) *message.Message {
	return &message.Message{ID: id, Role: role, CreatedAt: created.Unix()}
}

func TestTimelineTrack(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	start := at(2026, time.December, 7, 9, 0, 0)
	now := at(2026, time.December, 7, 18, 0, 0)

	t.Run("the first message gets no rule", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		require.Nil(t, tl.Track(&sty, timelineMsg("u1", message.User, start), now))
	})

	t.Run("a user message at the threshold gets a rule", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		tl.Track(&sty, timelineMsg("a1", message.Assistant, start), now)
		rule := tl.Track(&sty, timelineMsg("u1", message.User, start.Add(30*time.Minute)), now)
		require.NotNil(t, rule)
		require.Equal(t, GapRuleID("u1"), rule.ID())
		require.Contains(t, ansi.Strip(rule.Render(60)), " 30 min later ")
	})

	t.Run("a user message just under the threshold gets none", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		tl.Track(&sty, timelineMsg("a1", message.Assistant, start), now)
		require.Nil(t, tl.Track(&sty, timelineMsg("u1", message.User, start.Add(30*time.Minute-time.Second)), now))
	})

	t.Run("only user messages get a rule", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		tl.Track(&sty, timelineMsg("u1", message.User, start), now)
		require.Nil(t, tl.Track(&sty, timelineMsg("a1", message.Assistant, start.Add(2*time.Hour)), now))
		require.Nil(t, tl.Track(&sty, timelineMsg("t1", message.Tool, start.Add(4*time.Hour)), now))
	})

	t.Run("a job notice is a user message", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		tl.Track(&sty, timelineMsg("a1", message.Assistant, start), now)
		notice := timelineMsg("n1", message.User, start.Add(time.Hour))
		notice.MessageType = message.MessageTypeJobEvent
		require.NotNil(t, tl.Track(&sty, notice, now))
	})

	t.Run("the gap runs from the previous message's finish", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		prev := timelineMsg("a1", message.Assistant, start)
		prev.Parts = []message.ContentPart{message.Finish{Reason: message.FinishReasonEndTurn, Time: start.Add(20 * time.Minute).Unix()}}
		tl.Track(&sty, prev, now)
		require.Nil(t, tl.Track(&sty, timelineMsg("u1", message.User, start.Add(49*time.Minute)), now))
	})

	t.Run("the gap runs from the previous message's update", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		prev := timelineMsg("a1", message.Assistant, start)
		prev.UpdatedAt = start.Add(20 * time.Minute).Unix()
		tl.Track(&sty, prev, now)
		require.Nil(t, tl.Track(&sty, timelineMsg("u1", message.User, start.Add(49*time.Minute)), now))
	})

	t.Run("a prompt's update time is ignored", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		prev := timelineMsg("u1", message.User, start)
		prev.UpdatedAt = start.Add(20 * time.Minute).Unix()
		tl.Track(&sty, prev, now)
		require.NotNil(t, tl.Track(&sty, timelineMsg("u2", message.User, start.Add(30*time.Minute)), now))
	})

	t.Run("a finish wins over a later update", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		prev := timelineMsg("a1", message.Assistant, start)
		prev.UpdatedAt = start.Add(20 * time.Minute).Unix()
		prev.Parts = []message.ContentPart{message.Finish{Reason: message.FinishReasonEndTurn, Time: start.Unix()}}
		tl.Track(&sty, prev, now)
		require.NotNil(t, tl.Track(&sty, timelineMsg("u1", message.User, start.Add(40*time.Minute)), now))
	})

	t.Run("a finish without a time falls back to the creation time", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		prev := timelineMsg("a1", message.Assistant, start)
		prev.Parts = []message.ContentPart{message.Finish{Reason: message.FinishReasonEndTurn}}
		tl.Track(&sty, prev, now)
		require.NotNil(t, tl.Track(&sty, timelineMsg("u1", message.User, start.Add(40*time.Minute)), now))
	})

	t.Run("observing an update moves the gap's start", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		prev := timelineMsg("a1", message.Assistant, start)
		tl.Track(&sty, prev, now)
		prev.Parts = []message.ContentPart{message.Finish{Reason: message.FinishReasonEndTurn, Time: start.Add(time.Hour).Unix()}}
		tl.Observe(prev)
		require.Nil(t, tl.Track(&sty, timelineMsg("u1", message.User, start.Add(80*time.Minute)), now))
	})

	t.Run("an older message doesn't move the gap's start back", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		tl.Track(&sty, timelineMsg("a1", message.Assistant, start.Add(time.Hour)), now)
		tl.Track(&sty, timelineMsg("t1", message.Tool, start), now)
		require.Nil(t, tl.Track(&sty, timelineMsg("u1", message.User, start.Add(80*time.Minute)), now))
	})

	t.Run("messages without times are ignored", func(t *testing.T) {
		t.Parallel()
		var tl Timeline
		require.Nil(t, tl.Track(&sty, &message.Message{ID: "a0", Role: message.Assistant}, now))
		require.Nil(t, tl.Track(&sty, timelineMsg("u1", message.User, start), now))
		require.Nil(t, tl.Track(&sty, &message.Message{ID: "u2", Role: message.User}, now))
	})

	t.Run("merge keeps the later end", func(t *testing.T) {
		t.Parallel()
		var early, late Timeline
		early.Track(&sty, timelineMsg("a1", message.Assistant, start), now)
		late.Track(&sty, timelineMsg("a2", message.Assistant, start.Add(time.Hour)), now)

		merged := early
		merged.Merge(late)
		require.Nil(t, merged.Track(&sty, timelineMsg("u1", message.User, start.Add(80*time.Minute)), now))

		kept := late
		kept.Merge(early)
		require.Nil(t, kept.Track(&sty, timelineMsg("u1", message.User, start.Add(80*time.Minute)), now))
	})
}

func TestGapRuleItem(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	item := newGapRuleItem(&sty, "u1", "47 min later")

	t.Run("spans the width with the label centred", func(t *testing.T) {
		t.Parallel()
		out := ansi.Strip(item.Render(31))
		require.Equal(t, 31, ansi.StringWidth(out))
		require.Equal(t, "──────── 47 min later ─────────", out)
		require.Equal(t, out, ansi.Strip(item.RawRender(31)))
	})

	t.Run("an odd remainder goes right", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "─── 47 min later ────", ansi.Strip(item.Render(21)))
	})

	t.Run("just fits a line each side", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "─ 47 min later ─", ansi.Strip(item.Render(16)))
	})

	t.Run("too narrow for lines shows the label alone", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "47 min later", ansi.Strip(item.Render(15)))
		require.Equal(t, "47 min…", ansi.Strip(item.Render(7)))
		require.Empty(t, ansi.Strip(item.Render(0)))
	})

	t.Run("is not focusable or highlightable", func(t *testing.T) {
		t.Parallel()
		var it list.Item = item
		_, focusable := it.(list.Focusable)
		_, highlightable := it.(list.Highlightable)
		require.False(t, focusable)
		require.False(t, highlightable)
		require.True(t, item.Finished())
		require.Equal(t, "u1:gap", item.ID())
	})
}

func stampedUserItem(text string, created time.Time, now *time.Time) *UserMessageItem {
	sty := styles.TokyoNight()
	msg := &message.Message{
		ID:        "u1",
		Role:      message.User,
		CreatedAt: created.Unix(),
		Parts:     []message.ContentPart{message.TextContent{Text: text}},
	}
	opts := ToolItemOptions{}
	if now != nil {
		opts.Now = func() time.Time { return *now }
	}
	return ExtractMessageItems(&sty, msg, nil, opts, nil)[0].(*UserMessageItem)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(ansi.Strip(s), "\n")
	return line
}

func TestUserMessageStamp(t *testing.T) {
	t.Parallel()

	created := at(2026, time.December, 7, 14, 2, 0)
	now := at(2026, time.December, 7, 15, 0, 0)
	// RawRender caps the width at width-2, so the content is 40 wide.
	const width, contentWidth = 42, 40

	t.Run("right-aligns the time on the first line", func(t *testing.T) {
		t.Parallel()
		item := stampedUserItem("hello\n\nsecond paragraph", created, &now)
		out := item.RawRender(width)
		first := firstLine(out)
		require.Equal(t, contentWidth, ansi.StringWidth(first))
		require.True(t, strings.HasPrefix(first, "hello"), first)
		require.True(t, strings.HasSuffix(first, " 14:02"), first)
		require.Contains(t, ansi.Strip(out), "second paragraph")
		require.Equal(t, 1, strings.Count(ansi.Strip(out), "14:02"))
	})

	t.Run("a one-line prompt is stamped", func(t *testing.T) {
		t.Parallel()
		first := firstLine(stampedUserItem("hi", created, &now).RawRender(width))
		require.True(t, strings.HasSuffix(first, "14:02"), first)
	})

	t.Run("fits with exactly the gap to spare", func(t *testing.T) {
		t.Parallel()
		text := strings.Repeat("a", contentWidth-promptStampGap-len("14:02"))
		first := firstLine(stampedUserItem(text, created, &now).RawRender(width))
		require.Equal(t, text+"  14:02", first)
	})

	t.Run("omitted when it would crowd the text", func(t *testing.T) {
		t.Parallel()
		text := strings.Repeat("a", contentWidth-promptStampGap-len("14:02")+1)
		out := stampedUserItem(text, created, &now).RawRender(width)
		require.NotContains(t, ansi.Strip(out), "14:02")
	})

	t.Run("omitted without a clock", func(t *testing.T) {
		t.Parallel()
		out := stampedUserItem("hello", created, nil).RawRender(width)
		require.NotContains(t, ansi.Strip(out), "14:02")
	})

	t.Run("omitted without a creation time", func(t *testing.T) {
		t.Parallel()
		item := stampedUserItem("hello", created, &now)
		item.message.CreatedAt = 0
		require.Equal(t, "hello", strings.TrimRight(firstLine(item.RawRender(width)), " "))
	})

	t.Run("rewords when the day changes", func(t *testing.T) {
		t.Parallel()
		clock := now
		item := stampedUserItem("hello", created, &clock)
		require.True(t, strings.HasSuffix(firstLine(item.Render(width)), " 14:02"))
		clock = clock.Add(24 * time.Hour)
		require.True(t, strings.HasSuffix(firstLine(item.Render(width)), " Mon 14:02"))
		clock = clock.Add(24 * time.Hour)
		require.True(t, strings.HasSuffix(firstLine(item.RawRender(width)), " Mon 14:02"))
	})
}
