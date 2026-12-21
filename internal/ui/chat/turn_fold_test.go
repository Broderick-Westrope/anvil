package chat

import (
	"slices"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

// turnBuilder builds chat items for turn tests, one second apart.
type turnBuilder struct {
	sty *styles.Styles
	now int64
}

func newTurnBuilder() *turnBuilder {
	sty := styles.TokyoNight()
	return &turnBuilder{sty: &sty, now: 1_000_000}
}

func (b *turnBuilder) tick() int64 {
	b.now++
	return b.now
}

func (b *turnBuilder) user(id string) MessageItem {
	msg := &message.Message{ID: id, Role: message.User, CreatedAt: b.tick(), Parts: []message.ContentPart{message.TextContent{Text: "do it"}}}
	return NewUserMessageItem(b.sty, msg, attachments.NewRenderer(b.sty.Attachments))
}

func (b *turnBuilder) steer(id string) MessageItem {
	msg := &message.Message{
		ID: id, Role: message.User, MessageType: message.MessageTypeSubagentInjection, CreatedAt: b.tick(),
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceHuman, Kind: message.InjectionKindSteer, Text: "also this"}}),
	}
	return NewUserMessageItem(b.sty, msg, attachments.NewRenderer(b.sty.Attachments))
}

// retry is a harness retry carried in a plain message with injection
// parts, as older sessions stored them.
func (b *turnBuilder) retry(id string) MessageItem {
	msg := &message.Message{
		ID: id, Role: message.User, CreatedAt: b.tick(),
		Parts: message.InjectionParts([]message.InjectionContent{{Source: message.InjectionSourceHarness, Kind: message.InjectionKindRetry, Attempt: 1, MaxAttempts: 3, Reason: "overloaded"}}),
	}
	return NewUserMessageItem(b.sty, msg, attachments.NewRenderer(b.sty.Attachments))
}

func (b *turnBuilder) notice(id string) MessageItem {
	msg := &message.Message{ID: id, Role: message.User, MessageType: message.MessageTypeJobEvent, CreatedAt: b.tick(), Parts: []message.ContentPart{message.TextContent{Text: "- Job 019 printed a line matching your watch (ready): up"}}}
	return NewJobEventMessageItem(b.sty, msg)
}

// assistantMsg is an assistant message with text, finished with reason
// ("" for one still streaming).
func (b *turnBuilder) assistantMsg(id, text string, reason message.FinishReason) *message.Message {
	msg := &message.Message{ID: id, Role: message.Assistant, CreatedAt: b.tick(), Parts: []message.ContentPart{message.TextContent{Text: text}}}
	if reason != "" {
		msg.Parts = append(msg.Parts, message.Finish{Reason: reason, Time: b.tick()})
	}
	return msg
}

func (b *turnBuilder) assistant(id, text string, reason message.FinishReason) MessageItem {
	return NewAssistantMessageItem(b.sty, b.assistantMsg(id, text, reason))
}

func (b *turnBuilder) compaction(id string) MessageItem {
	msg := b.assistantMsg(id, "summary of the session so far", message.FinishReasonEndTurn)
	msg.MessageType = message.MessageTypeCompaction
	return newCompactionItem(b.sty, msg)
}

// tool is a finished tool call named name, with result metadata (which
// may be "") and an error result when failed.
func (b *turnBuilder) tool(id, name, metadata string, failed bool) MessageItem {
	call := message.ToolCall{ID: id, Name: name, Input: "{}", Finished: true}
	result := &message.ToolResult{ToolCallID: id, Content: "ok", Metadata: metadata, IsError: failed, FinishedAt: b.tick() * 1000}
	return NewToolMessageItem(b.sty, "msg-"+id, call, result, false, ToolItemOptions{})
}

func (b *turnBuilder) bash(id string) MessageItem { return b.tool(id, "bash", "", false) }

func (b *turnBuilder) info(msg *message.Message) MessageItem {
	return NewAssistantInfoItem(b.sty, msg, &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}, time.Unix(msg.CreatedAt-5, 0))
}

func TestFoldTurns(t *testing.T) {
	t.Parallel()

	type want struct {
		key                     string
		start, end, reply, rEnd int
		footer                  bool
		ended                   bool
		silent                  bool
	}
	tests := map[string]struct {
		items func(b *turnBuilder) []MessageItem
		want  []want
	}{
		"finished turn folds everything before the reply": {
			items: func(b *turnBuilder) []MessageItem {
				done := b.assistantMsg("a2", "Done.", message.FinishReasonEndTurn)
				return []MessageItem{
					b.user("u1"), b.assistant("a1", "Looking.", message.FinishReasonToolUse), b.bash("t1"), b.bash("t2"),
					NewAssistantMessageItem(b.sty, done), b.info(done),
				}
			},
			want: []want{{key: "u1", start: 0, end: 6, reply: 4, rEnd: 5, footer: true, ended: true}},
		},
		"streaming text folds the tools before it": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.bash("t1"), b.assistant("a1", "So far", "")}
			},
			want: []want{{key: "u1", start: 0, end: 3, reply: 2, rEnd: 3, footer: false}},
		},
		"tools the reply called stay after it": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.bash("t1"), b.assistant("a1", "Next", message.FinishReasonToolUse), b.bash("t2")}
			},
			want: []want{{key: "u1", start: 0, end: 4, reply: 2, rEnd: 3, footer: false}},
		},
		"no text yet folds nothing": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.bash("t1"), b.bash("t2")}
			},
		},
		"text right after the message folds nothing": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.assistant("a1", "Hi", message.FinishReasonToolUse), b.bash("t1")}
			},
		},
		"a notice after a tool row joins the run": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.bash("t1"), b.notice("n1"), b.bash("t2"), b.assistant("a1", "Done", message.FinishReasonEndTurn)}
			},
			want: []want{{key: "u1", start: 0, end: 5, reply: 4, rEnd: 5, footer: false, ended: true}},
		},
		"a notice on the first step joins the run": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.notice("n1"), b.bash("t1"), b.assistant("a1", "Done", message.FinishReasonEndTurn)}
			},
			want: []want{{key: "u1", start: 0, end: 4, reply: 3, rEnd: 4, footer: false, ended: true}},
		},
		"a steer after tool-use narration joins the run": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.assistant("a1", "Looking", message.FinishReasonToolUse), b.steer("s1"), b.bash("t1"), b.assistant("a2", "Done", message.FinishReasonEndTurn)}
			},
			want: []want{{key: "u1", start: 0, end: 5, reply: 4, rEnd: 5, footer: false, ended: true}},
		},
		"an injection in a plain message joins the run": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.bash("t1"), b.retry("r1"), b.bash("t2"), b.assistant("a1", "Done", message.FinishReasonEndTurn)}
			},
			want: []want{{key: "u1", start: 0, end: 5, reply: 4, rEnd: 5, footer: false, ended: true}},
		},
		"a notice after the footer starts a run": {
			items: func(b *turnBuilder) []MessageItem {
				done := b.assistantMsg("a1", "Done", message.FinishReasonEndTurn)
				return []MessageItem{
					b.user("u1"), b.bash("t1"), NewAssistantMessageItem(b.sty, done), b.info(done),
					b.notice("n1"), b.bash("t2"), b.assistant("a2", "Seen", message.FinishReasonEndTurn),
				}
			},
			want: []want{
				{key: "u1", start: 0, end: 4, reply: 2, rEnd: 3, footer: true, ended: true},
				{key: "n1", start: 4, end: 7, reply: 6, rEnd: 7, footer: false, ended: true},
			},
		},
		"a notice after an unfinished message starts a run": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{
					b.user("u1"), b.bash("t1"), b.assistant("a1", "Killed", ""),
					b.notice("n1"), b.bash("t2"), b.assistant("a2", "Seen", message.FinishReasonEndTurn),
				}
			},
			want: []want{
				{key: "u1", start: 0, end: 3, reply: 2, rEnd: 3, footer: false, ended: true},
				{key: "n1", start: 3, end: 6, reply: 5, rEnd: 6, footer: false, ended: true},
			},
		},
		"a human message after a tool-use stop starts a turn": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{
					b.user("u1"), b.bash("t1"), b.assistant("a1", "Trying", message.FinishReasonToolUse), b.bash("t2"),
					b.user("u2"), b.bash("t3"), b.assistant("a2", "Done", ""),
				}
			},
			want: []want{
				{key: "u1", start: 0, end: 4, reply: 2, rEnd: 3, footer: false, ended: true},
				{key: "u2", start: 4, end: 7, reply: 6, rEnd: 7, footer: false},
			},
		},
		"items before the first message don't fold": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.assistant("a0", "Earlier", message.FinishReasonToolUse), b.bash("t1"), b.assistant("a1", "Later", "")}
			},
		},
		"a compaction is never the reply": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.bash("t1"), b.compaction("c1"), b.bash("t2")}
			},
		},
		"the reply before a compaction folds it nothing": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.user("u1"), b.bash("t1"), b.assistant("a1", "Real", message.FinishReasonToolUse), b.compaction("c1")}
			},
			want: []want{{key: "u1", start: 0, end: 3, reply: 2, rEnd: 3, footer: false, ended: true}},
		},
		"a compaction after a silent wake leaves it folded": {
			items: func(b *turnBuilder) []MessageItem {
				done := b.assistantMsg("a1", "", message.FinishReasonEndTurn)
				return []MessageItem{b.notice("n1"), b.bash("t1"), NewAssistantMessageItem(b.sty, done), b.info(done), b.compaction("c1")}
			},
			want: []want{{key: "n1", start: 0, end: 4, reply: 4, rEnd: 4, ended: true, silent: true}},
		},
		"a wake after a compaction is a turn of its own": {
			items: func(b *turnBuilder) []MessageItem {
				done := b.assistantMsg("a1", "", message.FinishReasonEndTurn)
				return []MessageItem{b.compaction("c1"), b.notice("n1"), b.bash("t1"), NewAssistantMessageItem(b.sty, done), b.info(done)}
			},
			want: []want{{key: "n1", start: 1, end: 5, reply: 5, rEnd: 5, ended: true, silent: true}},
		},
		"a footer for another message isn't the reply's": {
			items: func(b *turnBuilder) []MessageItem {
				halted := b.assistantMsg("a2", "", message.FinishReasonEndTurn)
				return []MessageItem{b.user("u1"), b.bash("t1"), b.assistant("a1", "Next", message.FinishReasonToolUse), b.bash("t2"), b.info(halted)}
			},
			want: []want{{key: "u1", start: 0, end: 5, reply: 2, rEnd: 3, footer: false}},
		},
		"a wake that wrote nothing folds whole": {
			items: func(b *turnBuilder) []MessageItem {
				done := b.assistantMsg("a1", "", message.FinishReasonEndTurn)
				return []MessageItem{b.notice("n1"), b.bash("t1"), NewAssistantMessageItem(b.sty, done), b.info(done)}
			},
			want: []want{{key: "n1", start: 0, end: 4, reply: 4, rEnd: 4, ended: true, silent: true}},
		},
		"a silent wake after a finished turn folds on its own": {
			items: func(b *turnBuilder) []MessageItem {
				reply := b.assistantMsg("a1", "Done", message.FinishReasonEndTurn)
				quiet := b.assistantMsg("a2", "", message.FinishReasonEndTurn)
				return []MessageItem{
					b.user("u1"), b.bash("t1"), NewAssistantMessageItem(b.sty, reply), b.info(reply),
					b.notice("n1"), b.notice("n2"), NewAssistantMessageItem(b.sty, quiet), b.info(quiet),
				}
			},
			want: []want{
				{key: "u1", start: 0, end: 4, reply: 2, rEnd: 3, footer: true, ended: true},
				{key: "n1", start: 4, end: 8, reply: 8, rEnd: 8, ended: true, silent: true},
			},
		},
		"a wake still running folds nothing": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.notice("n1"), b.bash("t1")}
			},
		},
		"a wake that ended in an error folds nothing": {
			items: func(b *turnBuilder) []MessageItem {
				return []MessageItem{b.notice("n1"), b.bash("t1"), b.assistant("a1", "", message.FinishReasonError)}
			},
		},
		"a wake a person steered isn't silent": {
			items: func(b *turnBuilder) []MessageItem {
				done := b.assistantMsg("a1", "", message.FinishReasonEndTurn)
				return []MessageItem{b.notice("n1"), b.bash("t1"), b.steer("s1"), b.bash("t2"), NewAssistantMessageItem(b.sty, done), b.info(done)}
			},
		},
		"a wake that compacted isn't silent": {
			items: func(b *turnBuilder) []MessageItem {
				summary := b.assistantMsg("c1", "summary of the session so far", message.FinishReasonEndTurn)
				summary.MessageType = message.MessageTypeCompaction
				return []MessageItem{b.notice("n1"), b.bash("t1"), NewAssistantMessageItem(b.sty, summary), b.info(summary)}
			},
		},
		"a person's turn with no text isn't silent": {
			items: func(b *turnBuilder) []MessageItem {
				done := b.assistantMsg("a1", "", message.FinishReasonEndTurn)
				return []MessageItem{b.user("u1"), b.bash("t1"), NewAssistantMessageItem(b.sty, done), b.info(done)}
			},
		},
		"a branch summary starts a turn": {
			items: func(b *turnBuilder) []MessageItem {
				summary := "earlier"
				return []MessageItem{
					b.user("u1"), b.bash("t1"), b.assistant("a1", "Old", message.FinishReasonToolUse), b.bash("t2"),
					NewBranchSummaryItem(b.sty, "anchor", "bs1", "general", &summary), b.bash("t3"), b.assistant("a2", "New", ""),
				}
			},
			want: []want{
				{key: "u1", start: 0, end: 4, reply: 2, rEnd: 3, footer: false, ended: true},
				{key: "bs1", start: 4, end: 7, reply: 6, rEnd: 7, footer: false},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			folds := FoldTurns(tc.items(newTurnBuilder()))
			var got []want
			for _, f := range folds {
				got = append(got, want{key: f.Key, start: f.Start, end: f.End, reply: f.Reply, rEnd: f.ReplyEnd, footer: f.Footer, ended: f.Ended, silent: f.Silent})
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestFoldTurns_SilentWakeFoldsItsNotice(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	done := b.assistantMsg("a1", "", message.FinishReasonEndTurn)
	hi := b.assistantMsg("a0", "Hi", message.FinishReasonEndTurn)
	items := []MessageItem{b.user("u0"), NewAssistantMessageItem(b.sty, hi), b.info(hi), b.notice("n1"), b.bash("t1"), NewAssistantMessageItem(b.sty, done), b.info(done)}

	folds := FoldTurns(items)

	require.Len(t, folds, 1)
	from, to := folds[0].FoldedRange()
	require.Equal(t, []int{3, 7}, []int{from, to})
}

func TestFoldTurns_ReplyIncludesDiagramSegments(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	msg := b.assistantMsg("a1", "Here:\n```mermaid\ngraph TD\nA-->B\n```\nAfter.", message.FinishReasonEndTurn)
	head := NewAssistantMessageItem(b.sty, msg).(*AssistantMessageItem)
	head.segment = &assistantSegment{text: "Here:"}
	diagram := NewDiagramItem(b.sty, msg, 1, "graph TD\nA-->B\n", nil)
	tail := NewAssistantMessageItem(b.sty, msg).(*AssistantMessageItem)
	tail.segment = &assistantSegment{index: 2, text: "After."}
	items := []MessageItem{b.user("u1"), b.bash("t1"), head, diagram, tail, b.info(msg)}

	folds := FoldTurns(items)

	require.Len(t, folds, 1)
	require.Equal(t, 2, folds[0].Reply)
	require.Equal(t, 5, folds[0].ReplyEnd)
	require.True(t, folds[0].Footer)
	from, to := folds[0].FoldedRange()
	require.Equal(t, []int{1, 2}, []int{from, to})
}

func TestRunningTurn(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	done := []MessageItem{b.user("u1"), b.bash("t1"), b.assistant("a1", "Done.", message.FinishReasonEndTurn)}
	tests := map[string]struct {
		items []MessageItem
		want  string
	}{
		"empty":              {},
		"ended":              {items: done},
		"first turn running": {items: []MessageItem{b.user("u"), b.bash("t")}, want: "u"},
		"later turn running": {items: append(slices.Clone(done), b.user("u2"), b.bash("t2")), want: "u2"},
		"between tool steps": {items: append(slices.Clone(done), b.user("u3"), b.assistant("a3", "Next", message.FinishReasonToolUse)), want: "u3"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start, ok := RunningTurn(tc.items)
			require.Equal(t, tc.want != "", ok)
			if ok {
				require.Equal(t, tc.want, tc.items[start].ID())
			} else {
				require.Zero(t, start)
			}
		})
	}
}
