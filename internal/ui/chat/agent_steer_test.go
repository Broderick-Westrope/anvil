package chat

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

const (
	steerInput    = `{"resume":"gui-v1-single-chief","description":"GUI v1 single-chief","prompt":"Also check the serve contract.\nThen rebase on main."}`
	queuedMeta    = `{"delivery":"queued","child_session_id":"lead-sess"}`
	backgroundMet = `{"delivery":"background","child_session_id":"lead-sess"}`
)

// steerItem returns a task item for input, a lead's when lead is set,
// with result, or none when it's nil.
func steerItem(t *testing.T, input string, lead bool, result *message.ToolResult) (*AgentToolMessageItem, *styles.Styles) {
	t.Helper()
	sty := styles.TokyoNight()
	item := NewAgentToolMessageItem(&sty, message.ToolCall{ID: "c1", Name: agent.TaskToolName, Input: input, Finished: true}, result, false)
	item.lead = lead
	return item, &sty
}

func queuedResult() *message.ToolResult {
	return &message.ToolResult{ToolCallID: "c1", Content: "Subagent gui-v1-single-chief is still running, so your message was queued for it.", Metadata: queuedMeta}
}

func renderLines(item *AgentToolMessageItem, width int) []string {
	lines := strings.Split(ansi.Strip(item.Render(width)), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return lines
}

func TestAQueuedSteerReadsAsAMessageNotAFinishedLead(t *testing.T) {
	t.Parallel()
	item, sty := steerItem(t, steerInput, true, queuedResult())

	lines := renderLines(item, 120)

	require.Equal(t, []string{
		ansi.Strip(sty.Tool.IconSteer.String()) + " Steer → GUI v1 single-chief",
		"queued, read at next step · Also check the serve contract. Then rebase on main.",
	}, lines)
	require.Equal(t, "Steer → GUI v1 single-chief", item.ToolDrillInLabel())
}

func TestASteerShowsHowItsMessageWasDelivered(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		input  string
		lead   bool
		result *message.ToolResult
		cancel bool
		icon   func(*styles.Styles) string
		lines  []string
	}{
		"sending": {
			input: steerInput, lead: true,
			icon:  func(s *styles.Styles) string { return s.Tool.IconPending.String() },
			lines: []string{"Steer → GUI v1 single-chief", "sending · Also check the serve contract. Then rebase on main."},
		},
		"refused": {
			input: `{"resume":"tidy","prompt":"go","command":"build"}`, lead: true,
			result: &message.ToolResult{ToolCallID: "c1", Content: "\n a new command is a new task; start a new lead\nmore", IsError: true},
			icon:   func(s *styles.Styles) string { return s.Tool.IconError.String() },
			lines:  []string{"Steer → tidy /build", "not delivered · a new command is a new task; start a new lead"},
		},
		"cancelled": {
			input: steerInput, lead: true, cancel: true,
			icon:  func(s *styles.Styles) string { return s.Tool.IconCancelled.String() },
			lines: []string{"Steer → GUI v1 single-chief", "cancelled · Also check the serve contract. Then rebase on main."},
		},
		"older queued result without a delivery": {
			input: steerInput, lead: true,
			result: &message.ToolResult{ToolCallID: "c1", Content: "Subagent x is still running, so your message was queued for it."},
			icon:   func(s *styles.Styles) string { return s.Tool.IconSteer.String() },
			lines:  []string{"Steer → GUI v1 single-chief", "queued, read at next step · Also check the serve contract. Then rebase on main."},
		},
		"another subagent's queued steer": {
			input:  `{"resume":"fixer-3a2f","description":"Fix the bug","prompt":"also X"}`,
			result: &message.ToolResult{ToolCallID: "c1", Metadata: queuedMeta},
			icon:   func(s *styles.Styles) string { return s.Tool.IconSteer.String() },
			lines:  []string{"Steer → Fixer — Fix the bug", "queued, read at next step · also X"},
		},
		"a background subagent's steer before its result": {
			input: `{"resume":"fixer-3a2f","prompt":"also X","run_in_background":true}`,
			icon:  func(s *styles.Styles) string { return s.Tool.IconPending.String() },
			lines: []string{"Steer → Fixer", "sending · also X"},
		},
		"a background subagent's refused steer": {
			input:  `{"resume":"fixer-3a2f","prompt":"also X","run_in_background":true}`,
			result: &message.ToolResult{ToolCallID: "c1", Content: "closed", IsError: true},
			icon:   func(s *styles.Styles) string { return s.Tool.IconError.String() },
			lines:  []string{"Steer → Fixer", "not delivered · closed"},
		},
		"refused without a message": {
			input: `{"resume":"tidy","prompt":"go"}`, lead: true,
			result: &message.ToolResult{ToolCallID: "c1", Content: "  \n", IsError: true},
			icon:   func(s *styles.Styles) string { return s.Tool.IconError.String() },
			lines:  []string{"Steer → tidy", "not delivered"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			item, sty := steerItem(t, tc.input, tc.lead, tc.result)
			if tc.cancel {
				item.SetStatus(ToolStatusCanceled)
			}

			lines := renderLines(item, 120)

			want := append([]string{ansi.Strip(tc.icon(sty)) + " " + tc.lines[0]}, tc.lines[1:]...)
			require.Equal(t, want, lines)
		})
	}
}

func TestResumesThatRunTheSubagentKeepTheirCard(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		input  string
		result *message.ToolResult
	}{
		"foreground resume running": {input: `{"resume":"fixer-3a2f","prompt":"more"}`},
		"foreground resume done":    {input: `{"resume":"fixer-3a2f","prompt":"more"}`, result: &message.ToolResult{ToolCallID: "c1", Content: "done"}},
		"foreground resume refused": {input: `{"resume":"fixer-3a2f","prompt":"more"}`, result: &message.ToolResult{ToolCallID: "c1", Content: "no", IsError: true}},
		"background start":          {input: `{"subagent_type":"fixer","prompt":"go","run_in_background":true}`, result: &message.ToolResult{ToolCallID: "c1", Metadata: backgroundMet}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			item, _ := steerItem(t, tc.input, false, tc.result)

			out := ansi.Strip(item.Render(120))

			require.NotContains(t, out, "Steer")
			require.Contains(t, out, "0 turns · 0 tools")
			require.Nil(t, item.ToolDrillIn())
			require.Empty(t, item.ToolDrillInLabel())
		})
	}
}

func TestANewLeadKeepsItsCard(t *testing.T) {
	t.Parallel()
	item, sty := steerItem(t, `{"description":"Tidy the docs","prompt":"go"}`, true, &message.ToolResult{ToolCallID: "c1", Metadata: backgroundMet})
	item.SetBackgroundChild(false, session.SubagentCallCompleted, time.Now())

	lines := renderLines(item, 120)

	require.Equal(t, ansi.Strip(sty.Tool.IconSuccess.String())+" Lead — Tidy the docs", lines[0])
	require.Equal(t, "0 turns · 0 tools", lines[1])
}

func TestAResumedSteerLabelsTheLeadsWorkAsTheLeads(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		running bool
		state   session.SubagentCallState
		word    string
	}{
		"running":                    {running: true, state: session.SubagentCallRunning, word: "working"},
		"running in another process": {state: session.SubagentCallRunning, word: "working"},
		"completed":                  {state: session.SubagentCallCompleted, word: "completed"},
		"failed":                     {state: session.SubagentCallFailed, word: "failed"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			item, sty := steerItem(t, steerInput, true, &message.ToolResult{ToolCallID: "c1", Content: "Started", Metadata: backgroundMet})
			item.SetStartedAt(time.Unix(100, 0))
			item.SetBackgroundChild(tc.running, tc.state, time.Unix(130, 0))
			item.IncrementTurns()
			item.IncrementToolCalls(4)

			lines := renderLines(item, 120)

			require.Equal(t, ansi.Strip(sty.Tool.IconSteer.String())+" Steer → GUI v1 single-chief", lines[0])
			require.Equal(t, "resumed in background · Also check the serve contract. Then rebase on main.", lines[1])
			require.True(t, strings.HasPrefix(lines[2], "lead "+tc.word+" · 1 turns · 4 tools"), lines[2])
		})
	}
}

func TestASubagentsResumedSteerNamesItASubagent(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, `{"resume":"fixer-3a2f","prompt":"also X","run_in_background":true}`, false, &message.ToolResult{ToolCallID: "c1", Content: "Started"})
	item.SetBackgroundChild(false, session.SubagentCallCompleted, time.Now())

	lines := renderLines(item, 120)

	require.Equal(t, "resumed in background · also X", lines[1])
	require.True(t, strings.HasPrefix(lines[2], "subagent completed · 0 turns"), lines[2])
}

func TestAResumedSteerWithoutItsRowShowsNoLeadState(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, steerInput, true, &message.ToolResult{ToolCallID: "c1", Metadata: backgroundMet})

	require.Len(t, renderLines(item, 120), 2)
	require.Equal(t, "lead-sess", item.SteerTarget(), "its result names the lead's session")
}

func TestACompactSteerIsItsHeader(t *testing.T) {
	t.Parallel()
	item, sty := steerItem(t, steerInput, true, queuedResult())
	item.SetCompact(true)

	require.Equal(t, []string{ansi.Strip(sty.Tool.IconSteer.String()) + " Steer → GUI v1 single-chief"}, renderLines(item, 120))
}

func TestASteerRowIsCutAtTheWidth(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, steerInput, true, queuedResult())

	lines := strings.Split(item.Render(40), "\n")

	require.Equal(t, 40, ansi.StringWidth(lines[1]))
	require.True(t, strings.HasSuffix(ansi.Strip(lines[1]), "…"))
}

func runMsg(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	require.NotNil(t, cmd)
	return cmd()
}

func TestASteerOpensItsOwnDrillIn(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, steerInput, true, queuedResult())
	item.SetChildSessionID("lead-sess")

	require.Empty(t, item.AgentDrillIn(), "a click opens the steer, not the lead")
	require.Same(t, item, item.ToolDrillIn())
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyRight}, {Code: 'l', Text: "l"}} {
		handled, cmd := item.HandleKeyEvent(k)
		require.True(t, handled)
		require.Equal(t, util.ToolDrillInMsg{ToolItem: item, Label: "Steer → GUI v1 single-chief"}, runMsg(t, cmd))
	}
}

func TestAStartedSubagentsCardStillOpensItsSession(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, `{"subagent_type":"fixer","description":"Fix","prompt":"go"}`, false, &message.ToolResult{ToolCallID: "c1"})
	item.SetChildSessionID("child")

	require.Equal(t, "child", item.AgentDrillIn())
	handled, cmd := item.HandleKeyEvent(tea.KeyPressMsg{Code: tea.KeyRight})
	require.True(t, handled)
	require.Equal(t, util.AgentDrillInMsg{SessionID: "child", Label: "Fixer: Fix"}, runMsg(t, cmd))
}

func detailText(items []MessageItem, width int) []string {
	out := make([]string, len(items))
	for i, it := range items {
		lines := strings.Split(ansi.Strip(it.Render(width)), "\n")
		for j := range lines {
			lines[j] = strings.TrimSpace(lines[j])
		}
		out[i] = strings.Join(lines, "\n")
	}
	return out
}

func TestASteersDrillInShowsTheMessageItsDeliveryAndTheLead(t *testing.T) {
	t.Parallel()
	item, sty := steerItem(t, steerInput, true, queuedResult())
	item.SetTargetState("needs you")

	items := BuildToolDetailItems(sty, item, nil)

	text := detailText(items, 200)
	require.Equal(t, ansi.Strip(sty.Tool.IconSteer.String())+" Steer → GUI v1 single-chief", text[0])
	require.Contains(t, text[1], "Message")
	require.Equal(t, "Also check the serve contract.\nThen rebase on main.", text[2], "the full message")
	require.Contains(t, text[3], "Delivery")
	require.Equal(t, "The lead was still running, so the message was queued for it. It reads the message at its next step, and its result will show what it did with it.", text[4])
	require.Contains(t, text[5], "Lead")
	require.Equal(t, "GUI v1 single-chief (gui-v1-single-chief) · needs you  → open", text[6])
	require.Len(t, items, 7)

	target := items[6]
	require.Equal(t, "lead-sess", target.(AgentDrillInHandler).AgentDrillIn(), "a click opens the lead")
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyRight}, {Code: 'l', Text: "l"}, {Code: tea.KeyEnter}} {
		handled, cmd := target.(KeyEventHandler).HandleKeyEvent(k)
		require.True(t, handled)
		require.Equal(t, util.AgentDrillInMsg{SessionID: "lead-sess", Label: "GUI v1 single-chief"}, runMsg(t, cmd))
	}
	handled, _ := target.(KeyEventHandler).HandleKeyEvent(tea.KeyPressMsg{Code: 'x', Text: "x"})
	require.False(t, handled)
}

func TestAResumedSteersDrillInTakesTheLeadFromItsRow(t *testing.T) {
	t.Parallel()
	item, sty := steerItem(t, steerInput, true, &message.ToolResult{ToolCallID: "c1", Content: "Started"})
	item.SetBackgroundChild(true, session.SubagentCallRunning, time.Time{})
	item.SetChildSessionID("row-sess")

	items := BuildToolDetailItems(sty, item, nil)

	text := detailText(items, 200)
	require.Equal(t, "The lead wasn't running, so it was resumed in the background with this message. Its result arrives as a notice.", text[4])
	require.Equal(t, "GUI v1 single-chief (gui-v1-single-chief) · working  → open", text[6])
	require.Equal(t, "row-sess", items[6].(AgentDrillInHandler).AgentDrillIn())
}

func TestASteersDrillInWithoutTheSessionPointsToTheLeadsPanel(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		input  string
		lead   bool
		result *message.ToolResult
		target string
		sent   string
	}{
		"older lead result": {
			input: steerInput, lead: true, result: &message.ToolResult{ToolCallID: "c1", Content: "queued"},
			target: "GUI v1 single-chief\nIts session isn't recorded on this call. Open it from the Leads panel (ctrl+x).",
			sent:   "The lead was still running, so the message was queued for it. It reads the message at its next step, and its result will show what it did with it.",
		},
		"refused subagent steer": {
			input: `{"resume":"fixer-3a2f","prompt":"x","run_in_background":true}`, result: &message.ToolResult{ToolCallID: "c1", Content: " closed \n", IsError: true},
			target: "Fixer\nIts session isn't recorded on this call.",
			sent:   "Not delivered: closed",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			item, sty := steerItem(t, tc.input, tc.lead, tc.result)

			text := detailText(BuildToolDetailItems(sty, item, nil), 200)

			require.Equal(t, tc.sent, text[4])
			require.Equal(t, tc.target, text[6])
		})
	}
}

func TestAStartedSubagentsDrillInIsTheToolDetail(t *testing.T) {
	t.Parallel()
	item, sty := steerItem(t, `{"subagent_type":"fixer","prompt":"go"}`, false, &message.ToolResult{ToolCallID: "c1"})

	text := detailText(BuildToolDetailItems(sty, item, nil), 200)

	require.Contains(t, text[0], "Task")
	require.Contains(t, text[1], "Input")
}

func TestTheLeadRowChangesOnlyWhenItsFocusDoes(t *testing.T) {
	t.Parallel()
	item, sty := steerItem(t, steerInput, true, queuedResult())
	items := BuildToolDetailItems(sty, item, nil)
	row, ok := items[len(items)-1].(*steerTargetItem)
	require.True(t, ok)
	blurred := row.Render(80)

	row.SetFocused(false)
	require.Zero(t, row.Version(), "an unchanged focus doesn't redraw the row")
	row.SetFocused(true)
	require.Equal(t, uint64(1), row.Version())
	require.NotEqual(t, blurred, row.Render(80), "a focused row shows the focus bar")
	row.SetFocused(true)
	require.Equal(t, uint64(1), row.Version())
}

func TestTheRowFollowsTheLeadNotTheStateRecordedForTheDrillIn(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, steerInput, true, &message.ToolResult{ToolCallID: "c1", Content: "Started", Metadata: backgroundMet})
	item.SetBackgroundChild(true, session.SubagentCallRunning, time.Time{})
	item.SetTargetState("needs you")

	item.SetBackgroundChild(false, session.SubagentCallCompleted, time.Now())

	require.True(t, strings.HasPrefix(renderLines(item, 120)[2], "lead completed · "))
}

func TestAQueuedDeliveryWinsOverABackgroundMarker(t *testing.T) {
	t.Parallel()
	// The background feature marks every chief result running until its
	// row loads, and a queued steer has none.
	item, _ := steerItem(t, steerInput, true, queuedResult())
	item.SetBackgroundChild(true, session.SubagentCallRunning, time.Time{})

	require.Equal(t, "queued, read at next step · Also check the serve contract. Then rebase on main.", renderLines(item, 120)[1])
	require.Len(t, renderLines(item, 120), 2)
	require.False(t, item.Spinning(), "a steer draws no animation")
}

func TestAForegroundResumeThatQueuedIsASteer(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, `{"resume":"fixer-3a2f","prompt":"also X"}`, false, &message.ToolResult{ToolCallID: "c1", Metadata: queuedMeta})

	require.Equal(t, "queued, read at next step · also X", renderLines(item, 120)[1])
	require.Equal(t, "lead-sess", item.SteerTarget())
}

func TestASteerBeingSentHasNoDrillInYet(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, steerInput, true, nil)

	require.Nil(t, item.ToolDrillIn())
	require.Empty(t, item.AgentDrillIn())
	handled, cmd := item.HandleKeyEvent(tea.KeyPressMsg{Code: tea.KeyRight})
	require.True(t, handled, "not the generic tool detail either")
	require.Nil(t, cmd)
	require.False(t, item.Spinning())
}

func TestASteerWaitingForARestartIsNotSentYet(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, steerInput, true, nil)
	item.SetStatus(ToolStatusWaitingForRestart)

	lines := renderLines(item, 120)

	require.Contains(t, lines[0], "waiting for restart")
	require.True(t, strings.HasPrefix(lines[1], "not sent yet · "), lines[1])
}

func TestAResumedSteersLeadLineIsCutAtTheWidth(t *testing.T) {
	t.Parallel()
	item, _ := steerItem(t, steerInput, true, &message.ToolResult{ToolCallID: "c1", Content: "Started", Metadata: backgroundMet})
	item.SetBackgroundChild(false, session.SubagentCallInterrupted, time.Now())
	item.SetStartedAt(time.Now().Add(-time.Hour))
	item.SetTokens(1_234_567)
	item.SetCost(12.5)

	lines := strings.Split(item.Render(40), "\n")

	require.Len(t, lines, 3)
	require.Equal(t, 40, ansi.StringWidth(lines[2]))
	require.True(t, strings.HasSuffix(ansi.Strip(lines[2]), "…"), lines[2])
}

func TestTheLeadRowLeavesOutAHandleItsNameAlreadyIs(t *testing.T) {
	t.Parallel()
	item, sty := steerItem(t, `{"resume":"tidy","prompt":"go"}`, true, &message.ToolResult{ToolCallID: "c1", Metadata: queuedMeta})

	text := detailText(BuildToolDetailItems(sty, item, nil), 200)

	require.Equal(t, "tidy  → open", text[len(text)-1])
}
