package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// newBackgroundTaskItem returns a task item whose tool result, the
// "started in the background" text, has already arrived.
func newBackgroundTaskItem(t *testing.T, sty *styles.Styles) *AgentToolMessageItem {
	t.Helper()
	tc := message.ToolCall{
		ID:       "agent-1",
		Name:     "task",
		Input:    `{"subagent_type":"fixer","description":"Fix the bug","run_in_background":true}`,
		Finished: true,
	}
	item := NewAgentToolMessageItem(sty, tc, &message.ToolResult{ToolCallID: "agent-1", Content: "Started subagent fixer-3a2f in the background"}, false)
	item.SetStartedAt(time.Now().Add(-time.Minute))
	item.SetFinishedAt(time.Now())
	return item
}

func TestBackgroundTaskItemRunsWhileItsChildRuns(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	item := newBackgroundTaskItem(t, &sty)

	item.SetBackgroundChild(true, session.SubagentCallRunning, time.Time{})
	item.SetFinishedAt(time.Now())

	require.True(t, item.BackgroundRunning())
	require.True(t, item.Spinning())
	require.False(t, item.Finished())
	require.True(t, item.Advance())
	require.Equal(t, "1m", item.elapsed(), "the elapsed time is live, not stopped at the tool result")
	out := ansi.Strip(item.Render(120))
	require.NotContains(t, out, ansi.Strip(sty.Tool.IconSuccess.String()))
}

func TestBackgroundTaskItemShowsItsChildsEnd(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()

	tests := map[string]struct {
		state    session.SubagentCallState
		icon     string
		wantWord string
	}{
		"completed":                  {state: session.SubagentCallCompleted, icon: sty.Tool.IconSuccess.String()},
		"failed":                     {state: session.SubagentCallFailed, icon: sty.Tool.IconError.String(), wantWord: "failed"},
		"interrupted":                {state: session.SubagentCallInterrupted, icon: sty.Tool.IconError.String(), wantWord: "interrupted"},
		"cancelled":                  {state: session.SubagentCallCancelled, icon: sty.Tool.IconCancelled.String(), wantWord: "cancelled"},
		"running in another process": {state: session.SubagentCallRunning, icon: sty.Tool.IconPending.String()},
		"unknown state":              {state: "paused", icon: sty.Tool.IconSuccess.String()},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			item := newBackgroundTaskItem(t, &sty)
			item.SetStartedAt(time.Unix(100, 0))

			item.SetBackgroundChild(false, tc.state, time.Unix(145, 0))
			item.SetFinishedAt(time.Unix(500, 0))

			require.False(t, item.BackgroundRunning())
			require.False(t, item.Spinning())
			require.Equal(t, "45s", item.elapsed(), "the timer stops at the child's finish")
			out := ansi.Strip(item.Render(120))
			require.Contains(t, out, ansi.Strip(tc.icon)+" Fixer")
			wantStats := "0 turns · 0 tools · 45s"
			if tc.wantWord != "" {
				wantStats += " · " + tc.wantWord
			}
			lines := strings.Split(out, "\n")
			require.Equal(t, wantStats, strings.TrimSpace(lines[len(lines)-1]))
		})
	}
}

func TestBackgroundTaskItemRunsBeforeItsToolResultArrives(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	tc := message.ToolCall{
		ID:    "agent-1",
		Name:  "task",
		Input: `{"subagent_type":"fixer","description":"Fix the bug","run_in_background":true}`,
	}
	item := NewAgentToolMessageItem(&sty, tc, nil, false)

	item.SetBackgroundChild(true, session.SubagentCallRunning, time.Time{})

	require.True(t, item.BackgroundRunning())
	require.True(t, item.Spinning())
}

func TestTaskItemShowsItsToolResultUntilMarkedBackground(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()

	// A subagent's nested task call runs in the foreground whatever its
	// input says, and nothing loads a row for it.
	item := newBackgroundTaskItem(t, &sty)

	require.False(t, item.BackgroundRunning())
	require.False(t, item.Spinning())
	require.Contains(t, ansi.Strip(item.Render(120)), ansi.Strip(sty.Tool.IconSuccess.String())+" Fixer")
}

func TestRefusedBackgroundTaskItemShowsItsError(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	tc := message.ToolCall{
		ID:       "agent-1",
		Name:     "task",
		Input:    `{"subagent_type":"fixer","description":"Fix the bug","run_in_background":true}`,
		Finished: true,
	}

	item := NewAgentToolMessageItem(&sty, tc, &message.ToolResult{ToolCallID: "agent-1", Content: "refused", IsError: true}, false)

	require.False(t, item.BackgroundRunning())
	require.False(t, item.Spinning())
	require.Contains(t, ansi.Strip(item.Render(120)), ansi.Strip(sty.Tool.IconError.String())+" Fixer")
}
