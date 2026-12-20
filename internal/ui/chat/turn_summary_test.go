package chat

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestTurnSummaryCounts(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		folded func(t *testing.T, b *turnBuilder) []MessageItem
		want   string
	}{
		"tools agents and hooks": {
			folded: func(t *testing.T, b *turnBuilder) []MessageItem {
				hooked := hooksMetadata(t, map[string]any{"name": "a", "decision": "none"}, map[string]any{"name": "b", "decision": "none", "skipped": true})
				return []MessageItem{
					b.tool("t1", "bash", hooked, false), b.bash("t2"), b.tool("t3", "view", hooked, false),
					b.tool("t4", "task", "", false), b.tool("t5", "agentic_fetch", "", false),
				}
			},
			want: "▸ 3 tools · 2 agents · 2 hooks",
		},
		"one of each": {
			folded: func(t *testing.T, b *turnBuilder) []MessageItem {
				hooked := hooksMetadata(t, map[string]any{"name": "a", "decision": "none"})
				return []MessageItem{b.tool("t1", "bash", hooked, false), b.tool("t2", "task", "", false)}
			},
			want: "▸ 1 tool · 1 agent · 1 hook",
		},
		"a denied call counts only as blocked": {
			folded: func(t *testing.T, b *turnBuilder) []MessageItem {
				denied := hooksMetadata(t, map[string]any{"name": "guard", "decision": "deny"})
				return []MessageItem{b.tool("t1", "bash", denied, true), b.tool("t2", "bash", "", true), b.tool("t3", "bash", "", true)}
			},
			want: "▸ 3 tools · 1 hook · 2 failed · 1 blocked",
		},
		"text before the tools": {
			folded: func(t *testing.T, b *turnBuilder) []MessageItem {
				return []MessageItem{b.assistant("a0", "Looking", message.FinishReasonToolUse), b.bash("t1"), b.bash("t2")}
			},
			want: "▸ 2 tools",
		},
		"only earlier text": {
			folded: func(t *testing.T, b *turnBuilder) []MessageItem {
				return []MessageItem{b.assistant("a0", "Thinking out loud", message.FinishReasonToolUse)}
			},
			want: "▸ earlier text",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newTurnBuilder()
			s := NewTurnSummaryItem(b.sty, "u1")
			s.SetTurn(tc.folded(t, b), nil, nil, false)
			require.Equal(t, tc.want, ansi.Strip(s.RawRender(120)))
		})
	}
}

func TestTurnSummaryOfASilentWake(t *testing.T) {
	t.Parallel()

	notice := func(b *turnBuilder, id, text string, leads bool) MessageItem {
		msg := &message.Message{ID: id, Role: message.User, MessageType: message.MessageTypeJobEvent, CreatedAt: b.tick(), Parts: []message.ContentPart{message.TextContent{Text: text}}}
		item := NewJobEventMessageItem(b.sty, msg).(*JobEventMessageItem)
		item.leads = leads
		return item
	}
	tests := map[string]struct {
		turn func(b *turnBuilder) []MessageItem
		want string
	}{
		"a chief's notices count as lead updates": {
			turn: func(b *turnBuilder) []MessageItem {
				return []MessageItem{
					notice(b, "n1", "<system_reminder>\n- Lead fix-it asks, question q1:\n  which way?\n- Subagent tidy (lead) completed:\n  done\n</system_reminder>", true),
					b.tool("t1", "question_answer", "", false),
					notice(b, "n2", "- Subagent docs (lead) failed:\n  boom", false),
				}
			},
			want: "▸ handled 3 lead updates · 1 tool · 1s",
		},
		"the user's own answers and messages aren't updates": {
			turn: func(b *turnBuilder) []MessageItem {
				return []MessageItem{notice(b, "n1", "- You answered q1 (lead fix-it):\n  yes\n- You messaged fix-it: go on\n- Subagent fix-it (lead) completed:\n  done", true)}
			},
			want: "▸ handled 1 lead update",
		},
		"a wake a hook halted shows the block": {
			turn: func(b *turnBuilder) []MessageItem {
				denied := hooksMetadata(t, map[string]any{"name": "guard", "decision": "deny"})
				return []MessageItem{notice(b, "n1", "- Job 019 printed a line matching your watch (ready): up", false), b.tool("t1", "bash", denied, true)}
			},
			want: "▸ handled 1 background update · 1 tool · 1 hook · 1 blocked · 1s",
		},
		"one background update": {
			turn: func(b *turnBuilder) []MessageItem {
				return []MessageItem{notice(b, "n1", "- Job 019 printed a line matching your watch (ready): up", false)}
			},
			want: "▸ handled 1 background update",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newTurnBuilder()
			turn := tc.turn(b)
			s := NewTurnSummaryItem(b.sty, "n1")
			s.SetTurn(turn, turn, nil, false)
			require.Equal(t, tc.want, ansi.Strip(s.RawRender(120)))
		})
	}
}

func TestTurnSummaryCountsUpdatesOnlyWhenTheNoticeFolds(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	first := b.notice("n1")
	mid := b.notice("n2")
	tool := b.bash("t1")
	s := NewTurnSummaryItem(b.sty, "n1")
	s.SetTurn([]MessageItem{mid, tool}, []MessageItem{first, mid, tool}, nil, false)

	require.Equal(t, "▸ 1 tool · 2s", ansi.Strip(s.RawRender(120)), "a turn with a reply keeps today's line")

	s.SetTurn(nil, []MessageItem{first}, nil, false)
	require.Equal(t, "▸ earlier text", ansi.Strip(s.RawRender(120)), "a line folding nothing isn't a silent wake")
}

func TestTurnSummaryShowsDurationAndExpandedGlyph(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	user := b.user("u1")
	tool := b.bash("t1")
	b.now += 98
	reply := b.assistant("a1", "Done", message.FinishReasonEndTurn)
	s := NewTurnSummaryItem(b.sty, "u1")
	s.SetTurn([]MessageItem{tool}, []MessageItem{user, tool, reply}, nil, false)

	require.Equal(t, "▸ 1 tool · 1m41s", ansi.Strip(s.RawRender(120)))

	s.SetTurn([]MessageItem{tool}, []MessageItem{user, tool, reply}, nil, true)
	require.True(t, s.Expanded())
	require.Equal(t, "▾ 1 tool · 1m41s", ansi.Strip(s.RawRender(120)))
}

func TestTurnSummaryMergesTheFooter(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	user := b.user("u1")
	tool := b.bash("t1")
	msg := b.assistantMsg("a1", "Done", message.FinishReasonEndTurn)
	reply := NewAssistantMessageItem(b.sty, msg)
	info := b.info(msg)
	s := NewTurnSummaryItem(b.sty, "u1")
	s.SetTurn([]MessageItem{tool}, []MessageItem{user, tool, reply, info}, info, false)

	out := ansi.Strip(s.RawRender(120))

	footer := ansi.Strip(info.(*AssistantInfoItem).footerText())
	require.Contains(t, out, footer+" · 1 tool ▸")
	require.NotContains(t, out, "\n", "the footer and the counts share a line")
	require.Equal(t, info, s.Footer())
}

func TestTurnSummaryFollowsABackgroundTaskThatEndsLater(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	task := newBackgroundTaskItem(t, b.sty)
	task.SetBackgroundChild(true, session.SubagentCallRunning, time.Time{})
	user := b.user("u1")
	s := NewTurnSummaryItem(b.sty, "u1")
	s.SetTurn([]MessageItem{task}, []MessageItem{user, task}, nil, false)
	before := s.Version()
	require.Equal(t, "▸ 1 agent · 1 running", ansi.Strip(s.RawRender(120)), "the folded row's spinner shows as running")

	task.SetBackgroundChild(false, session.SubagentCallFailed, time.Unix(b.now+30, 0))

	require.Greater(t, s.Version(), before, "the summary re-renders when an item in its turn changes")
	require.Equal(t, "▸ 1 agent · 1 failed · 30s", ansi.Strip(s.RawRender(120)))
}

func TestTurnSummarySetTurnBumpsOnlyOnChange(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	tool := b.bash("t1")
	s := NewTurnSummaryItem(b.sty, "u1")
	s.SetTurn([]MessageItem{tool}, []MessageItem{tool}, nil, false)
	v := s.Version()

	s.SetTurn([]MessageItem{tool}, []MessageItem{tool}, nil, false)
	require.Equal(t, v, s.Version())

	s.SetTurn([]MessageItem{tool}, []MessageItem{tool}, nil, true)
	require.Greater(t, s.Version(), v)
	require.True(t, s.Expanded())
	require.False(t, s.Finished())
	require.Equal(t, "u1:turn-summary", s.ID())
	require.Equal(t, "u1", s.Key())
}

func TestTurnSummaryCountsRunningRows(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	streaming := NewToolMessageItem(b.sty, "m", message.ToolCall{ID: "s", Name: "bash", Input: "{"}, nil, false, ToolItemOptions{})
	stepping := NewToolMessageItem(b.sty, "m", message.ToolCall{ID: "r", Name: "bash", Input: "{}", Finished: true}, nil, false, ToolItemOptions{})
	stepping.SetStepRunning(true)
	orphaned := NewToolMessageItem(b.sty, "m", message.ToolCall{ID: "o", Name: "bash", Input: "{}", Finished: true}, nil, false, ToolItemOptions{})
	s := NewTurnSummaryItem(b.sty, "u1")
	s.SetTurn([]MessageItem{streaming, stepping, orphaned, b.bash("done")}, nil, nil, false)

	require.Equal(t, "▸ 4 tools · 2 running", ansi.Strip(s.RawRender(120)), "an orphaned call isn't running")

	v := s.Version()
	stepping.SetResult(&message.ToolResult{ToolCallID: "r", Content: "ok"})
	require.Greater(t, s.Version(), v)
	require.Equal(t, "▸ 4 tools · 1 running", ansi.Strip(s.RawRender(120)))
}

func TestTurnSummaryIgnoresTheReplyStreaming(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	tool := b.bash("t1")
	reply := NewAssistantMessageItem(b.sty, b.assistantMsg("a1", "Partial", "")).(*AssistantMessageItem)
	s := NewTurnSummaryItem(b.sty, "u1")
	s.SetTurn([]MessageItem{tool}, []MessageItem{b.user("u1"), tool, reply}, nil, false)
	v := s.Version()

	reply.SetMessage(b.assistantMsg("a1", "Partial and more", ""))

	require.Equal(t, v, s.Version(), "the reply streaming doesn't re-render the line")
}

func TestTurnSummaryNarrowAndSelectedText(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	s := NewTurnSummaryItem(b.sty, "u1")
	s.SetTurn([]MessageItem{b.bash("t1"), b.bash("t2"), b.bash("t3")}, nil, nil, false)

	require.Equal(t, "▸ 3 tools", s.SelectionSource())
	require.Equal(t, "▸ 3 t…", ansi.Strip(s.RawRender(8)), "the line fits the width less the item's padding")
}

func TestTurnSummaryDurationNeedsAStartAndALaterFinish(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	early := b.bash("t1") // Finishes before the message below.
	user := b.user("u1")
	pending := NewToolMessageItem(b.sty, "m", message.ToolCall{ID: "p", Name: "bash", Input: "{}", Finished: true}, nil, false, ToolItemOptions{})
	tests := map[string]struct {
		turn []MessageItem
		want string
	}{
		"no start":           {turn: []MessageItem{early}, want: "▸ 1 tool"},
		"no finish after it": {turn: []MessageItem{user, early, pending}, want: "▸ 1 tool"},
		"a later finish":     {turn: []MessageItem{user, b.bash("t2")}, want: "▸ 1 tool · 1s"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := NewTurnSummaryItem(b.sty, "u1")
			s.SetTurn([]MessageItem{early}, tc.turn, nil, false)
			require.Equal(t, tc.want, ansi.Strip(s.RawRender(120)))
		})
	}
}

func TestTurnSummaryWithAnUnfinishedFooterKeepsItsOwnLine(t *testing.T) {
	t.Parallel()

	b := newTurnBuilder()
	tool := b.bash("t1")
	unfinished := b.info(b.assistantMsg("a1", "Going", ""))
	finished := b.info(b.assistantMsg("a2", "Done", message.FinishReasonEndTurn))
	require.Empty(t, unfinished.RawRender(80), "a footer has nothing to show before its message finishes")
	require.Contains(t, ansi.Strip(finished.RawRender(80)), "via")

	s := NewTurnSummaryItem(b.sty, "u1")
	s.SetTurn([]MessageItem{tool}, []MessageItem{tool}, unfinished, false)

	require.Equal(t, "▸ 1 tool", ansi.Strip(s.RawRender(120)))
}
