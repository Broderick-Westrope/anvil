package model

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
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

	require.Equal(t, "Fix it (fixer-a) · needs you  → open", steerTargetRow(t, sty, item))
}

func TestASteersDrillInShowsALeadOutOfThePanelAsStopped(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("b", "Other")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	item, sty := queuedSteer(t, "chief", "chief", "a")

	require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: item}))
	require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: "not a steer"}))

	require.Equal(t, "Fix it (fixer-a) · stopped  → open", steerTargetRow(t, sty, item))
}

func TestASteersDrillInSaysWhetherASubagentThatIsntALeadRuns(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief   string
		running bool
		row     string
	}{
		"running":                  {running: true, row: "Fixer — Fix it (fixer-a) · working  → open"},
		"stopped":                  {row: "Fixer — Fix it (fixer-a) · stopped  → open"},
		"a closed lead in a chief": {chief: "chief", row: "Fix it (fixer-a) · stopped  → open"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newLeadsFixture(t)
			x.ws.chief = tc.chief
			x.ws.running = map[string]bool{"sub": tc.running}
			item, sty := queuedSteer(t, "s1", tc.chief, "sub")
			if tc.chief != "" {
				item, sty = queuedSteer(t, tc.chief, tc.chief, "sub")
			}
			item.SetTargetState("needs you")

			require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: item}))

			require.Equal(t, tc.row, steerTargetRow(t, sty, item), "an earlier state is replaced")
		})
	}
}

func TestASteerWithoutItsSessionClearsAnEarlierState(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.running = map[string]bool{"": true}
	item, sty := queuedSteer(t, "s1", "", "")
	item.SetTargetState("needs you")

	require.Nil(t, x.f.Observe(util.ToolDrillInMsg{ToolItem: item}))

	require.Equal(t, "Fixer — Fix it\nIts session isn't recorded on this call.", steerTargetRow(t, sty, item))
}

func TestAChiefsQueuedSteerStaysASteerOnceItsRowIsFoundMissing(t *testing.T) {
	t.Parallel()
	x := newBackgroundTasksFixture(t)
	x.ws.chief = "chief"
	assistant := message.Message{ID: "m1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "c1", Name: agent.TaskToolName, Input: `{"resume":"fixer-a","description":"Fix it","prompt":"also X"}`, Finished: true},
	}}
	require.Nil(t, x.f.Observe(created("chief", assistant)))
	item := x.show(t, assistant, "c1")
	result := message.ToolResult{ToolCallID: "c1", Name: agent.TaskToolName, Content: "queued", Metadata: `{"delivery":"queued","child_session_id":"sub"}`}
	item.SetResult(&result)

	ticks := x.handle(t, x.f.Observe(created("chief", message.Message{ID: "t1", Role: message.Tool, Parts: []message.ContentPart{result}})))

	require.Equal(t, []tea.Cmd{nil}, ticks, "no tick: nothing runs")
	require.False(t, item.BackgroundRunning())
	require.False(t, item.Spinning())
	lines := strings.Split(ansi.Strip(item.Render(120)), "\n")
	require.Len(t, lines, 2)
	require.Equal(t, "queued, read at next step · also X", strings.TrimSpace(lines[1]))
}
