package chat

import (
	"slices"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func assistantMessage(text string, finish *message.Finish, extra ...message.ContentPart) *message.Message {
	parts := []message.ContentPart{message.TextContent{Text: text}}
	parts = append(parts, extra...)
	if finish != nil {
		parts = append(parts, *finish)
	}
	return &message.Message{ID: "m", Role: message.Assistant, Parts: parts}
}

func finish(reason message.FinishReason) *message.Finish {
	return &message.Finish{Reason: reason}
}

func TestIsFinalAnswer(t *testing.T) {
	t.Parallel()

	toolCall := message.ToolCall{ID: "c1", Name: "bash", Finished: true}
	compaction := assistantMessage("Summary of the session.", finish(message.FinishReasonEndTurn))
	compaction.MessageType = message.MessageTypeCompaction

	tests := map[string]struct {
		msg  *message.Message
		want bool
	}{
		"end turn with text":   {msg: assistantMessage("Done.", finish(message.FinishReasonEndTurn)), want: true},
		"tool use narration":   {msg: assistantMessage("Now let me check the tests.", finish(message.FinishReasonToolUse), toolCall)},
		"canceled":             {msg: assistantMessage("Partial", finish(message.FinishReasonCanceled))},
		"error":                {msg: assistantMessage("Partial", finish(message.FinishReasonError))},
		"refused":              {msg: assistantMessage("Partial", finish(message.FinishReasonContentFilter))},
		"max tokens":           {msg: assistantMessage("Partial", finish(message.FinishReasonMaxTokens))},
		"empty text":           {msg: assistantMessage("", finish(message.FinishReasonEndTurn))},
		"whitespace text":      {msg: assistantMessage(" \n\t", finish(message.FinishReasonEndTurn))},
		"still streaming":      {msg: assistantMessage("Done so far", nil)},
		"compaction summary":   {msg: compaction},
		"end turn, whitespace": {msg: assistantMessage("\n  Done.  \n", finish(message.FinishReasonEndTurn)), want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, isFinalAnswer(tc.msg))
		})
	}
}

// lineStarts returns each rendered line's first two cells, stripped of ANSI.
func lineStarts(rendered string) []string {
	lines := strings.Split(ansi.Strip(rendered), "\n")
	starts := make([]string, len(lines))
	for i, line := range lines {
		starts[i] = ansi.Cut(line, 0, 2)
	}
	return starts
}

// markedLines returns the indexes of lines that start with the marker.
func markedLines(rendered string) []int {
	var marked []int
	for i, start := range lineStarts(rendered) {
		if start == finalAnswerMarker+" " {
			marked = append(marked, i)
		}
	}
	return marked
}

func TestFinalAnswerMarkerOnFirstLineOnly(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := "## Summary\n\nChanged the renderer so the answer stands out.\n\n- one\n- two\n\n```go\nfmt.Println(1)\n```"
	final := NewAssistantMessageItem(&sty, assistantMessage(text, finish(message.FinishReasonEndTurn))).(*AssistantMessageItem)
	interim := NewAssistantMessageItem(&sty, assistantMessage(text, finish(message.FinishReasonToolUse))).(*AssistantMessageItem)

	finalOut := final.Render(60)
	interimOut := interim.Render(60)

	finalLines := strings.Split(ansi.Strip(finalOut), "\n")
	require.Greater(t, len(finalLines), 5)
	first := slices.IndexFunc(finalLines, func(l string) bool { return strings.TrimSpace(l) != "" })
	require.Equal(t, []int{first}, markedLines(finalOut))
	require.Empty(t, markedLines(interimOut))
	for i, start := range lineStarts(finalOut) {
		if i != first {
			require.Equal(t, "  ", start, "line %d", i)
		}
	}

	// The marker sits in the padding, so the text doesn't shift.
	interimLines := strings.Split(ansi.Strip(interimOut), "\n")
	require.Len(t, finalLines, len(interimLines))
	for i := range finalLines {
		require.Equal(t, ansi.Cut(interimLines[i], 2, 200), ansi.Cut(finalLines[i], 2, 200), "line %d", i)
	}
}

func TestFinalAnswerMarkerSkipsThinkingFooter(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	msg := thinkingMessage("m", "pondering", "The answer.")
	msg.Parts = append(msg.Parts, *finish(message.FinishReasonEndTurn))
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)

	out := item.Render(60)
	lines := strings.Split(ansi.Strip(out), "\n")
	marked := markedLines(out)
	require.Len(t, marked, 1)
	require.Contains(t, lines[marked[0]], "The answer.")
	require.Contains(t, ansi.Strip(out), "Thought for")
}

func TestFinalAnswerFocusHidesMarker(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	item := NewAssistantMessageItem(&sty, assistantMessage("Done.", finish(message.FinishReasonEndTurn))).(*AssistantMessageItem)
	item.SetFocused(true)
	for _, start := range lineStarts(item.Render(60)) {
		require.Equal(t, "▌ ", start)
	}
	item.SetFocused(false)
	require.Len(t, markedLines(item.Render(60)), 1)
}

// TestFinalAnswerMarkerAppearsWhenStreamFinishes pins that the cached render
// picks up the marker once the finish part arrives, and only then.
func TestFinalAnswerMarkerAppearsWhenStreamFinishes(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	item := NewAssistantMessageItem(&sty, assistantMessage("All done here.", nil)).(*AssistantMessageItem)

	require.NotContains(t, item.Render(60), finalAnswerMarker)
	require.NotContains(t, item.Render(60), finalAnswerMarker, "a cached streaming render must not gain the marker")

	item.SetMessage(assistantMessage("All done here.", finish(message.FinishReasonEndTurn)))
	require.Len(t, markedLines(item.Render(60)), 1)
}

func TestFinalAnswerMarkerNotCopied(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := "Run `go test` and **check**."
	item := NewAssistantMessageItem(&sty, assistantMessage(text, finish(message.FinishReasonEndTurn))).(*AssistantMessageItem)
	require.Contains(t, item.Render(60), finalAnswerMarker)

	require.Equal(t, text, item.SelectionSource())
	require.NotContains(t, item.RawRender(60), finalAnswerMarker, "selection maps against RawRender")
}

func TestFinalAnswerMarkerOnlyInFirstNodeOfASplitMessage(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := "Intro\n\n```mermaid\nA --> B\n```\n\nOutro\n"
	for reason, wantFirst := range map[message.FinishReason]int{
		message.FinishReasonEndTurn: 1,
		message.FinishReasonToolUse: 0,
	} {
		items := NewAssistantMessageItems(&sty, assistantMessage(text, finish(reason)), fakeDiagrams{})
		require.Len(t, items, 3)
		for i, item := range items {
			want := 0
			if i == 0 {
				want = wantFirst
			}
			out := item.Render(60)
			require.Len(t, markedLines(out), want, "%s node %s", reason, item.ID())
			for j, start := range lineStarts(out) {
				if !slices.Contains(markedLines(out), j) {
					require.Equal(t, "  ", start, "%s node %s line %d", reason, item.ID(), j)
				}
			}
		}
	}
}

// TestFinalAnswerMarkerNeedsTextInTheNode pins that a head node holding only
// the "Thought for" line, before a leading diagram, gets no marker.
func TestFinalAnswerMarkerNeedsTextInTheNode(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	msg := thinkingMessage("m", "pondering", "```mermaid\nA --> B\n```\n")
	msg.Parts = append(msg.Parts, *finish(message.FinishReasonEndTurn))
	items := NewAssistantMessageItems(&sty, msg, fakeDiagrams{})
	require.Len(t, items, 2)
	head := items[0].Render(60)
	require.Contains(t, ansi.Strip(head), "Thought for")
	for _, item := range items {
		require.Empty(t, markedLines(item.Render(60)), "node %s", item.ID())
	}
}
