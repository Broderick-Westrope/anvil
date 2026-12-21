package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// formatNotice renders results and events as one notice, as delivery does.
func formatNotice(results []jobevents.ChildResult, events []jobevents.Event, remaining int, now time.Time) string {
	n := jobevents.Notice{Results: results, Remaining: remaining}
	for _, e := range events {
		n.AddEvent(e, now)
	}
	return n.Format()
}

func jobEventMessage(t *testing.T) *message.Message {
	t.Helper()
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	started := now.Add(-9 * time.Minute)
	events := []jobevents.Event{
		{
			JobID: "019",
			Kind:  jobevents.KindCompleted,
			Tail:  "FAIL apps/grpc/test/x.test.ts\nTests: 1 failed, 1 total",
			Info: shell.JobInfo{
				ID: "019", Description: "Run integration tests", Done: true, ExitCode: 1,
				StartedAt: started, CompletedAt: now,
			},
		},
		{
			JobID: "05A",
			Kind:  jobevents.KindMatched,
			Line:  "Server listening on :8080",
			Info:  shell.JobInfo{ID: "05A", Description: "Dev server", StartedAt: started},
		},
	}
	return &message.Message{
		ID:          "notice-1",
		Role:        message.User,
		MessageType: message.MessageTypeJobEvent,
		Parts:       []message.ContentPart{message.TextContent{Text: formatNotice(nil, events, 1, now)}},
	}
}

func TestJobEventMessageRendersCompactNotice(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	msg := jobEventMessage(t)
	items := ExtractMessageItems(&sty, msg, nil, ToolItemOptions{}, nil)
	require.Len(t, items, 1)
	item, ok := items[0].(*JobEventMessageItem)
	require.True(t, ok, "job_event messages must not render as user bubbles")

	out := ansi.Strip(item.Render(100))
	require.Contains(t, out, "Job (Completed) ID 019 exit 1")
	require.Contains(t, out, "Run integration tests")
	require.Contains(t, out, "Job (Watch) ID 05A")
	require.Contains(t, out, "Server listening on :8080")
	require.Contains(t, out, "(+1 more pending")
	require.NotContains(t, out, "FAIL apps/grpc", "tail lines are hidden when collapsed")
	require.NotContains(t, out, "system_reminder")
	require.NotContains(t, out, "Background job updates:")
	require.Equal(t, 3, strings.Count(out, "\n")+1, "one line per event plus the overflow note")

	userPrefix := ansi.Strip(sty.Messages.UserBlurred.Render())
	toolPrefix := ansi.Strip(sty.Messages.ToolCallBlurred.Render())
	for line := range strings.SplitSeq(item.Render(100), "\n") {
		require.True(t, strings.HasPrefix(line, sty.Messages.ToolCallBlurred.Render()), "notice uses the muted tool prefix")
		if userPrefix != toolPrefix {
			require.False(t, strings.HasPrefix(ansi.Strip(line), userPrefix))
		}
	}

	require.True(t, item.ToggleExpanded())
	expanded := ansi.Strip(item.Render(100))
	require.Contains(t, expanded, "FAIL apps/grpc/test/x.test.ts")
	require.Contains(t, expanded, "Tests: 1 failed, 1 total")
}

func TestJobNoticeHeader_KilledJob(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	out := ansi.Strip(renderJobNotice(&sty, "- Job 002 ended, killed when Anvil exited (15s): idle sleeper.", 100, false, false))
	require.Contains(t, out, "Job (Ended) ID 002 killed when Anvil exited · 15s idle sleeper")
	require.NotContains(t, out, "exit 1")
}

func TestUserMessageStillRendersAsUserItem(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	msg := &message.Message{
		ID:    "user-1",
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: "hello"}},
	}
	items := ExtractMessageItems(&sty, msg, nil, ToolItemOptions{}, nil)
	require.Len(t, items, 1)
	_, ok := items[0].(*UserMessageItem)
	require.True(t, ok)
}

func TestJobEventMessageRendersChildResultsCollapsed(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := formatNotice([]jobevents.ChildResult{{
		Text: "- Subagent fixer-3a2f (fixer, \"Fix it\") completed:\n  All fixed.\n  subagent_id: fixer-3a2f",
	}}, nil, 0, time.Now())
	msg := &message.Message{
		ID: "notice-2", Role: message.User, MessageType: message.MessageTypeJobEvent,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}
	item := ExtractMessageItems(&sty, msg, nil, ToolItemOptions{}, nil)[0].(*JobEventMessageItem)

	out := ansi.Strip(item.Render(100))
	require.Contains(t, out, `Subagent fixer-3a2f (fixer, "Fix it") completed:`)
	require.NotContains(t, out, "Background subagent results")
	require.NotContains(t, out, "All fixed.", "the result body is hidden when collapsed")
	require.True(t, item.ToggleExpanded())
	require.Contains(t, ansi.Strip(item.Render(100)), "All fixed.")
}

func TestChildResultIconShowsHowTheSubagentEnded(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()

	tests := map[string]string{
		"completed":   sty.Tool.IconSuccess.String(),
		"failed":      sty.Tool.IconError.String(),
		"interrupted": sty.Tool.IconError.String(),
		"cancelled":   sty.Tool.IconCancelled.String(),
	}
	for state, icon := range tests {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			text := formatNotice([]jobevents.ChildResult{{
				Text: "- Subagent fixer-3a2f (fixer, \"Fix it\") " + state + ":\n  Done.",
			}}, nil, 0, time.Now())
			msg := &message.Message{
				ID: "notice", Role: message.User, MessageType: message.MessageTypeJobEvent,
				Parts: []message.ContentPart{message.TextContent{Text: text}},
			}
			item := ExtractMessageItems(&sty, msg, nil, ToolItemOptions{}, nil)[0].(*JobEventMessageItem)

			require.Contains(t, ansi.Strip(item.Render(100)), ansi.Strip(icon)+" Subagent fixer-3a2f")
		})
	}
}

func TestExpandedChildResultWrapsLongLines(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := formatNotice([]jobevents.ChildResult{{
		Text: "- Subagent fixer-3a2f (fixer, \"Fix it\") completed:\n  The first paragraph is far longer than the notice is wide, so it ends with the word omega.",
	}}, nil, 0, time.Now())
	msg := &message.Message{
		ID: "notice-3", Role: message.User, MessageType: message.MessageTypeJobEvent,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}
	item := ExtractMessageItems(&sty, msg, nil, ToolItemOptions{}, nil)[0].(*JobEventMessageItem)
	item.ToggleExpanded()

	out := ansi.Strip(item.Render(50))
	require.Contains(t, out, "omega.")
	for line := range strings.SplitSeq(out, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), 50)
	}
}

func TestJobEventMessageChildResultHeaderShowsItsStateIcon(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	tests := map[string]string{
		"completed":   sty.Tool.IconSuccess.String(),
		"failed":      sty.Tool.IconError.String(),
		"interrupted": sty.Tool.IconError.String(),
		"cancelled":   sty.Tool.IconCancelled.String(),
	}
	for state, icon := range tests {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			text := formatNotice([]jobevents.ChildResult{{
				Text: "- Subagent fixer-3a2f (fixer, \"Fix it\") " + state + ":\n  Done.",
			}}, nil, 0, time.Now())
			msg := &message.Message{
				ID: "notice-4", Role: message.User, MessageType: message.MessageTypeJobEvent,
				Parts: []message.ContentPart{message.TextContent{Text: text}},
			}
			item := ExtractMessageItems(&sty, msg, nil, ToolItemOptions{}, nil)[0].(*JobEventMessageItem)

			out := ansi.Strip(item.Render(100))
			require.Contains(t, out, ansi.Strip(icon)+` Subagent fixer-3a2f (fixer, "Fix it") `+state+":")
		})
	}
}

func leadNoticeMessage() *message.Message {
	text := formatNotice([]jobevents.ChildResult{
		{Kind: jobevents.ResultChild, Text: "- Subagent fixer-3a2f (\"Fix the bug\") completed:\n  Fixed it.\n  Recorded: nothing new"},
		{Kind: jobevents.ResultQuestion, Text: "- Lead herdr-env-leak (\"HERDR env leak\", /build) asks, question q7:\n  Which branch should I push to?\n  main or the feature branch?"},
		{Kind: jobevents.ResultUpdate, Text: "- You messaged tidy-docs: skip the windows path"},
	}, nil, 0, time.Now())
	return &message.Message{
		ID: "notice-2", Role: message.User, MessageType: message.MessageTypeJobEvent,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}
}

func TestLeadQuestionNoticesShowInFullWhileResultsCollapse(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	items := ExtractMessageItems(&sty, leadNoticeMessage(), nil, ToolItemOptions{}, nil)
	require.Len(t, items, 1)
	item := items[0].(*JobEventMessageItem)

	collapsed := ansi.Strip(item.Render(100))

	require.Contains(t, collapsed, "? Lead herdr-env-leak (\"HERDR env leak\", /build) asks, question q7:")
	require.Contains(t, collapsed, "Which branch should I push to?", "a question is shown in full")
	require.Contains(t, collapsed, "main or the feature branch?")
	require.Contains(t, collapsed, "Subagent fixer-3a2f")
	require.NotContains(t, collapsed, "Fixed it.", "a result stays collapsed")
	require.Contains(t, collapsed, "You messaged tidy-docs: skip the windows path")
	require.NotContains(t, collapsed, "Questions from leads", "section titles are hidden")
	require.NotContains(t, collapsed, "Lead updates:")

	item.ToggleExpanded()
	require.Contains(t, ansi.Strip(item.Render(100)), "Fixed it.")
}

func TestTheChiefsLeadResultsAreLabelledLead(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	text := formatNotice([]jobevents.ChildResult{
		{Text: "- Subagent herdr-env-leak (lead, \"HERDR env leak\") completed:\n  Pushed the fix.\n  subagent_id: herdr-env-leak"},
		{Text: "- Subagent tidy-docs (lead) failed:\n  No text output.\n  subagent_id: tidy-docs"},
	}, nil, 0, time.Now())
	tests := map[string]struct {
		chief string
		want  []string
	}{
		"chief window": {chief: "chief", want: []string{
			`Lead herdr-env-leak ("HERDR env leak") completed`, "Lead tidy-docs failed",
		}},
		"elsewhere": {want: []string{
			`Subagent herdr-env-leak (lead, "HERDR env leak") completed:`, "Subagent tidy-docs (lead) failed:",
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			msg := &message.Message{
				ID: "notice-3", SessionID: "chief", Role: message.User, MessageType: message.MessageTypeJobEvent,
				Parts: []message.ContentPart{message.TextContent{Text: text}},
			}
			item := ExtractMessageItems(&sty, msg, nil, ToolItemOptions{ChiefSessionID: tc.chief}, nil)[0].(*JobEventMessageItem)

			out := ansi.Strip(item.Render(100))
			for _, want := range tc.want {
				require.Contains(t, out, want)
			}
		})
	}
}

func TestLeadQuestionHeaderFitsTheWidth(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()

	got := ansi.Strip(leadQuestionHeader(&sty, `- Lead fix ("Fix CI") asks, question q7:`, 12))

	require.Equal(t, `? Lead fix …`, got)
}

func TestACarriedNoticeShowsItsPreambleInFull(t *testing.T) {
	t.Parallel()

	sty := styles.TokyoNight()
	text := jobevents.Notice{
		Preamble: jobevents.CarriedPreamble,
		Results:  []jobevents.ChildResult{{Text: "- Subagent fixer-3a2f completed:\n  All fixed."}},
	}.Format()
	msg := &message.Message{
		ID: "notice-3", Role: message.User, MessageType: message.MessageTypeJobEvent,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}
	item := ExtractMessageItems(&sty, msg, nil, ToolItemOptions{}, nil)[0].(*JobEventMessageItem)

	out := strings.Join(strings.Fields(ansi.Strip(item.Render(60))), " ")
	require.Contains(t, out, jobevents.CarriedPreamble)
}

func TestTheChiefsWakeRuleIsHiddenFromTheNotice(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	text := "<system_reminder>\n" + jobevents.UpdatesTitle + "\n- update from lead-a\n" + jobevents.ChiefWakeClosing + "\n</system_reminder>"

	out := ansi.Strip(renderJobNotice(&sty, text, 300, true, true))

	require.Contains(t, out, "update from lead-a")
	require.NotContains(t, out, "wake rule")
	older := ansi.Strip(renderJobNotice(&sty, jobevents.ChiefWakeClosingPrefix+" older wording\n- update after it", 300, true, true))
	require.NotContains(t, older, "older wording", "a stored notice keeps its wording")
	require.Contains(t, older, "update after it", "lines after it still show")
}

func TestALeadsJobsBlockShowsAsOneLine(t *testing.T) {
	t.Parallel()
	sty := styles.TokyoNight()
	text := "<system_reminder>\n" + jobevents.ResultsTitle + "\n- Subagent tide-1 (lead, \"Fix decay\") completed:\n  Merged.\n  <background_jobs>\n  Handed to you: 019 e2e (running, 3s)\n  </background_jobs>\n</system_reminder>"

	out := ansi.Strip(renderJobNotice(&sty, text, 300, true, true))

	require.NotContains(t, out, "<background_jobs>")
	require.NotContains(t, out, "</background_jobs>")
	require.Contains(t, out, "Background jobs: handed on 019 e2e (running, 3s)")
}
