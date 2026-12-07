package chat

import (
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

const finalAnswerRule = "▎"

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

func TestFinalAnswerRuleOnEveryLine(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := "## Summary\n\nChanged the renderer so the answer stands out.\n\n- one\n- two\n\n```go\nfmt.Println(1)\n```"
	final := NewAssistantMessageItem(&sty, assistantMessage(text, finish(message.FinishReasonEndTurn))).(*AssistantMessageItem)
	interim := NewAssistantMessageItem(&sty, assistantMessage(text, finish(message.FinishReasonToolUse))).(*AssistantMessageItem)

	finalOut := final.Render(60)
	interimOut := interim.Render(60)

	starts := lineStarts(finalOut)
	require.Greater(t, len(starts), 5)
	for i, start := range starts {
		require.Equal(t, finalAnswerRule+" ", start, "line %d", i)
	}
	for i, start := range lineStarts(interimOut) {
		require.Equal(t, "  ", start, "line %d", i)
	}

	// The rule replaces the padding, so the text doesn't shift.
	finalLines := strings.Split(ansi.Strip(finalOut), "\n")
	interimLines := strings.Split(ansi.Strip(interimOut), "\n")
	require.Len(t, finalLines, len(interimLines))
	for i := range finalLines {
		require.Equal(t, ansi.Cut(interimLines[i], 2, 200), ansi.Cut(finalLines[i], 2, 200), "line %d", i)
	}
}

func TestFinalAnswerFocusShowsFocusRule(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	item := NewAssistantMessageItem(&sty, assistantMessage("Done.", finish(message.FinishReasonEndTurn))).(*AssistantMessageItem)
	item.SetFocused(true)
	for _, start := range lineStarts(item.Render(60)) {
		require.Equal(t, "▌ ", start)
	}
	item.SetFocused(false)
	for _, start := range lineStarts(item.Render(60)) {
		require.Equal(t, finalAnswerRule+" ", start)
	}
}

// TestFinalAnswerRuleAppearsWhenStreamFinishes pins that the cached render
// picks up the rule once the finish part arrives, and only then.
func TestFinalAnswerRuleAppearsWhenStreamFinishes(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	item := NewAssistantMessageItem(&sty, assistantMessage("All done here.", nil)).(*AssistantMessageItem)

	require.NotContains(t, item.Render(60), finalAnswerRule)
	require.NotContains(t, item.Render(60), finalAnswerRule, "a cached streaming render must not gain the rule")

	item.SetMessage(assistantMessage("All done here.", finish(message.FinishReasonEndTurn)))
	for _, start := range lineStarts(item.Render(60)) {
		require.Equal(t, finalAnswerRule+" ", start)
	}
}

func TestFinalAnswerRuleNotCopied(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := "Run `go test` and **check**."
	item := NewAssistantMessageItem(&sty, assistantMessage(text, finish(message.FinishReasonEndTurn))).(*AssistantMessageItem)
	require.Contains(t, item.Render(60), finalAnswerRule)

	require.Equal(t, text, item.SelectionSource())
	require.NotContains(t, item.RawRender(60), finalAnswerRule, "selection maps against RawRender")
}

func TestFinalAnswerRuleCoversEveryNodeOfASplitMessage(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := "Intro\n\n```mermaid\nA --> B\n```\n\nOutro\n"
	for reason, want := range map[message.FinishReason]string{
		message.FinishReasonEndTurn: finalAnswerRule + " ",
		message.FinishReasonToolUse: "  ",
	} {
		items := NewAssistantMessageItems(&sty, assistantMessage(text, finish(reason)), fakeDiagrams{})
		require.Len(t, items, 3)
		for _, item := range items {
			for _, start := range lineStarts(item.Render(60)) {
				require.Equal(t, want, start, "%s node %s", reason, item.ID())
			}
		}
	}
}
