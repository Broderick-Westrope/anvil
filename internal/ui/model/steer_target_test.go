package model

import (
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// queuedSteer is the item of a task call in sessionID that steered the
// subagent in target while it ran, a lead's when chief is sessionID.
func queuedSteer(t *testing.T, sessionID, chief, target string) (*chat.AgentToolMessageItem, *styles.Styles) {
	t.Helper()
	sty := styles.TokyoNight()
	msg := &message.Message{ID: "m1", SessionID: sessionID, Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "c1", Name: agent.TaskToolName, Input: `{"resume":"fixer-a","description":"Fix it","prompt":"also X"}`, Finished: true},
	}}
	results := map[string]message.ToolResult{"c1": {
		ToolCallID: "c1", Content: "queued", Metadata: `{"delivery":"queued","child_session_id":"` + target + `"}`,
	}}
	items := chat.ExtractMessageItems(&sty, msg, results, chat.ToolItemOptions{ChiefSessionID: chief}, nil)
	require.Len(t, items, 1)
	item, ok := items[0].(*chat.AgentToolMessageItem)
	require.True(t, ok)
	return item, &sty
}

// steerTargetRow is the steered subagent's row in item's drill-in.
func steerTargetRow(t *testing.T, sty *styles.Styles, item *chat.AgentToolMessageItem) string {
	t.Helper()
	items := chat.BuildToolDetailItems(sty, item, nil)
	lines := strings.Split(ansi.Strip(items[len(items)-1].Render(200)), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.Join(lines, "\n")
}

func TestASteersDrillInShowsItsLeadsStateFromTheLeadsPanel(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{askingLead("a", "Fix it", "Which branch?"), runningLead("b", "Other")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	item, sty := queuedSteer(t, "chief", "chief", "a")

	require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: item}))

	require.Equal(t, "Fix it · needs you  → open", steerTargetRow(t, sty, item))
}

func TestASteersDrillInLeavesAnUnknownLeadsStateOut(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("b", "Other")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	item, sty := queuedSteer(t, "chief", "chief", "a")

	require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: item}))
	require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: "not a steer"}))

	require.Equal(t, "Fix it  → open", steerTargetRow(t, sty, item))
}

func TestASteersDrillInOutsideAChiefSaysWhetherItsSubagentRuns(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief   string
		stopped bool
		row     string
	}{
		"running":           {row: "Fixer — Fix it · working  → open"},
		"stopped":           {stopped: true, row: "Fixer — Fix it · stopped  → open"},
		"in a chief window": {chief: "chief", row: "Fix it  → open"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newBackgroundTasksFixture(t)
			x.ws.chief = tc.chief
			if tc.stopped {
				x.ws.stopped["lead-sess"] = struct{}{}
			}
			item, sty := queuedSteer(t, "chief", tc.chief, "lead-sess")

			require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: item}))
			require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: "not a steer"}))

			require.Equal(t, tc.row, steerTargetRow(t, sty, item))
		})
	}
}

func TestASteerWithoutItsSessionAsksNothing(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.stopped[""] = struct{}{}
	item, sty := queuedSteer(t, "s1", "", "")

	require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: item}))

	require.Equal(t, "Fixer — Fix it\nIts session isn't recorded on this call.", steerTargetRow(t, sty, item))
}
