package chat

import (
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func finishedCompaction(createdAt time.Time) *message.Message {
	return &message.Message{
		ID: "c1", Role: message.Assistant, MessageType: message.MessageTypeCompaction, CreatedAt: createdAt.Unix(),
		Parts: []message.ContentPart{
			message.CompactionContent{Summary: "## Thread\nNaming the ferry release.", TokensBefore: 631_226, TokensAfter: 58_400},
			message.Finish{Reason: message.FinishReasonEndTurn},
		},
	}
}

func TestACompactionFoldsToOneLineAndOpensToItsSummary(t *testing.T) {
	t.Parallel()
	b := newTurnBuilder()
	at := time.Date(2026, 12, 21, 14, 32, 0, 0, time.Local)
	items := ExtractMessageItems(b.sty, finishedCompaction(at), nil, ToolItemOptions{}, nil)
	require.Len(t, items, 1)
	item, ok := items[0].(*CompactionItem)
	require.True(t, ok)

	folded := ansi.Strip(item.RawRender(100))
	require.Equal(t, 1, strings.Count(folded, "\n")+1)
	require.Contains(t, folded, "Context compacted: 631k → 58k, ")
	require.Contains(t, folded, "14:32")
	require.NotContains(t, folded, "ferry")

	require.True(t, item.ToggleExpanded())
	opened := ansi.Strip(item.RawRender(100))
	require.Contains(t, opened, "Context compacted")
	require.Contains(t, opened, "Naming the ferry release.")
	require.Contains(t, item.SelectionSource(), "Naming the ferry release.")

	require.False(t, item.ToggleExpanded())
	require.NotContains(t, ansi.Strip(item.RawRender(100)), "ferry")
}

func TestACompactionWithoutASizeAfterSaysWhatItHas(t *testing.T) {
	t.Parallel()
	b := newTurnBuilder()
	msg := finishedCompaction(time.Now())
	msg.Parts[0] = message.CompactionContent{Summary: "s", TokensBefore: 120_000}

	got := ansi.Strip(newCompactionItem(b.sty, msg).RawRender(100))

	require.Contains(t, got, "Context compacted: 120k, ")
}

func TestACompactionStillBeingWrittenIsOneLine(t *testing.T) {
	t.Parallel()
	b := newTurnBuilder()
	msg := &message.Message{
		ID: "c1", Role: message.Assistant, MessageType: message.MessageTypeCompaction,
		Parts: []message.ContentPart{message.TextContent{Text: "## Thread\nHalf"}},
	}
	item := newCompactionItem(b.sty, msg)

	got := ansi.Strip(item.RawRender(100))
	require.Equal(t, "Compacting context…", strings.TrimSpace(got))
	require.False(t, item.ToggleExpanded(), "nothing to fold until it's finished")
}

func TestACompactionThatFailedShowsItsError(t *testing.T) {
	t.Parallel()
	b := newTurnBuilder()
	msg := &message.Message{
		ID: "c1", Role: message.Assistant, MessageType: message.MessageTypeCompaction,
		Parts: []message.ContentPart{message.TextContent{Text: "Half"}, message.Finish{Reason: message.FinishReasonError, Message: "Summary failed, so nothing was compacted", Details: "overloaded"}},
	}

	require.Contains(t, ansi.Strip(newCompactionItem(b.sty, msg).RawRender(100)), "Summary failed, so nothing was compacted")
}

func TestOnlyAnAssistantMessageThatEndedItsTurnGetsTheInfoFooter(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		msg  *message.Message
		want bool
	}{
		"ended its turn": {
			msg:  &message.Message{Role: message.Assistant, Parts: []message.ContentPart{message.Finish{Reason: message.FinishReasonEndTurn}}},
			want: true,
		},
		"still running": {
			msg: &message.Message{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "Half"}}},
		},
		"stopped for a tool": {
			msg: &message.Message{Role: message.Assistant, Parts: []message.ContentPart{message.Finish{Reason: message.FinishReasonToolUse}}},
		},
		"a compaction": {msg: finishedCompaction(time.Now())},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, HasInfoFooter(tc.msg))
		})
	}
}

func TestCopyingACompactionCopiesItsSummaryOnceFinished(t *testing.T) {
	t.Parallel()
	writing := &message.Message{
		ID: "c1", Role: message.Assistant, MessageType: message.MessageTypeCompaction,
		Parts: []message.ContentPart{message.TextContent{Text: "Half"}},
	}
	tests := map[string]struct {
		msg       *message.Message
		key       rune
		wantText  string
		wantToast string
	}{
		"c on a finished one": {msg: finishedCompaction(time.Now()), key: 'c', wantText: "## Thread\nNaming the ferry release.", wantToast: "Summary copied to clipboard"},
		"y on a finished one": {msg: finishedCompaction(time.Now()), key: 'y', wantText: "## Thread\nNaming the ferry release.", wantToast: "Summary copied to clipboard"},
		"c while writing":     {msg: writing, key: 'c', wantText: "Half", wantToast: "Message copied to clipboard"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			item := newCompactionItem(newTurnBuilder().sty, tc.msg)

			handled, cmd := item.HandleKeyEvent(tea.KeyPressMsg{Code: tc.key, Text: string(tc.key)})

			require.True(t, handled)
			osc52, report := copySequence(t, cmd)
			require.Equal(t, tea.SetClipboard(tc.wantText)(), osc52)
			require.Equal(t, util.NewInfoMsg(tc.wantToast), report)
		})
	}
}

func copySequence(t *testing.T, cmd tea.Cmd) (osc52 tea.Msg, report tea.Msg) {
	t.Helper()
	require.NotNil(t, cmd)
	seq := reflect.ValueOf(cmd())
	require.Equal(t, reflect.Slice, seq.Kind(), "unexpected command shape %s", seq.Type())
	var cmds []tea.Cmd
	for i := range seq.Len() {
		if c, ok := seq.Index(i).Interface().(tea.Cmd); ok && c != nil {
			cmds = append(cmds, c)
		}
	}
	require.GreaterOrEqual(t, len(cmds), 2)
	return cmds[0](), cmds[len(cmds)-1]()
}

func TestACompactionRendersItsOwnLine(t *testing.T) {
	t.Parallel()
	b := newTurnBuilder()
	writing := &message.Message{
		ID: "c1", Role: message.Assistant, MessageType: message.MessageTypeCompaction,
		Parts: []message.ContentPart{message.TextContent{Text: "Half"}},
	}

	require.Contains(t, ansi.Strip(newCompactionItem(b.sty, finishedCompaction(time.Now())).Render(100)), "Context compacted")
	require.Contains(t, ansi.Strip(newCompactionItem(b.sty, writing).Render(100)), "Compacting context…")
}

func TestAnOpenCompactionRendersItsSummaryAsMarkdownAtEachWidth(t *testing.T) {
	t.Parallel()
	b := newTurnBuilder()
	msg := finishedCompaction(time.Now())
	msg.Parts[0] = message.CompactionContent{
		Summary:      "Naming the **ferry** release, then moving the tidepool importer onto the new queue before the studio-site launch.",
		TokensBefore: 120_000,
	}
	item := newCompactionItem(b.sty, msg)
	item.ToggleExpanded()

	wide := ansi.Strip(item.RawRender(93))
	narrow := ansi.Strip(item.RawRender(47))

	require.NotContains(t, wide, "**")
	fresh := newCompactionItem(b.sty, msg)
	fresh.ToggleExpanded()
	require.Equal(t, ansi.Strip(fresh.RawRender(47)), narrow)
	require.NotEqual(t, wide, narrow)
}

func TestCompactTokensRoundsFromAThousand(t *testing.T) {
	t.Parallel()
	tests := map[int]string{999: "999", 1000: "1k", 1499: "1k", 1500: "2k", 631_226: "631k", 999_999: "1000k", 1_000_000: "1.0M", 1_049_000: "1.0M"}
	for tokens, want := range tests {
		require.Equal(t, want, compactTokens(tokens), "tokens %d", tokens)
	}
}

func TestACompactionFromAnotherDayShowsItsDate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 18, 0, 0, 0, time.Local)
	tests := map[string]struct {
		at   time.Time
		want string
	}{
		"today":                      {at: time.Date(2026, 12, 21, 14, 32, 0, 0, time.Local), want: "14:32"},
		"the same day a year ago":    {at: time.Date(2025, 12, 21, 14, 32, 0, 0, time.Local), want: "21 Dec 14:32"},
		"the same day a month ago":   {at: time.Date(2026, 11, 21, 14, 32, 0, 0, time.Local), want: "21 Nov 14:32"},
		"another day the same month": {at: time.Date(2026, 12, 20, 14, 32, 0, 0, time.Local), want: "20 Dec 14:32"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, compactionTime(tc.at, now))
		})
	}
}

func TestAnUpdatedCompactionRendersItsNewSummary(t *testing.T) {
	t.Parallel()
	b := newTurnBuilder()
	item := newCompactionItem(b.sty, finishedCompaction(time.Now()))
	item.ToggleExpanded()
	require.Contains(t, ansi.Strip(item.RawRender(91)), "Naming the ferry release.")

	updated := finishedCompaction(time.Now())
	updated.Parts[0] = message.CompactionContent{Summary: "Moving the tidepool importer.", TokensBefore: 120_000}
	item.SetMessage(updated)

	got := ansi.Strip(item.RawRender(91))
	require.Contains(t, got, "Moving the tidepool importer.")
	require.NotContains(t, got, "ferry")
}

func TestClickingAFinishedCompactionOpensIt(t *testing.T) {
	t.Parallel()
	b := newTurnBuilder()
	item := newCompactionItem(b.sty, finishedCompaction(time.Now()))

	require.False(t, item.HandleMouseClick(ansi.MouseRight, 0, 0))
	require.False(t, item.expanded)
	require.False(t, item.HandleMouseClick(ansi.MouseLeft, 0, 0))
	require.True(t, item.expanded)
}
