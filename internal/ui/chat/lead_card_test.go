package chat

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func chiefTaskMessage(sessionID, input string) *message.Message {
	return &message.Message{ID: "m1", SessionID: sessionID, Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "c1", Name: agent.TaskToolName, Input: input, Finished: true},
	}}
}

func agentItem(t *testing.T, msg *message.Message, opts ToolItemOptions) *AgentToolMessageItem {
	t.Helper()
	sty := styles.TokyoNight()
	items := ExtractMessageItems(&sty, msg, nil, opts, nil)
	require.Len(t, items, 1)
	item, ok := items[0].(*AgentToolMessageItem)
	require.True(t, ok)
	return item
}

func TestTaskCardsInTheChiefAreLeads(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		session, input string
		header, label  string
	}{
		"new lead on a command": {
			session: "chief", input: `{"description":"Fix HERDR env leak","prompt":"go","command":"build","arguments":"plans/x.md"}`,
			header: "Lead — Fix HERDR env leak /build", label: "Fix HERDR env leak",
		},
		"new lead on a brief": {
			session: "chief", input: `{"description":"Tidy the docs","prompt":"go"}`,
			header: "Lead — Tidy the docs", label: "Tidy the docs",
		},
		"resume names no type from its handle": {
			session: "chief", input: `{"resume":"tidy-the-docs","prompt":"also this"}`,
			header: "Steer → tidy-the-docs", label: "tidy-the-docs",
		},
		"a lead's own task call": {
			session: "lead", input: `{"subagent_type":"fixer","description":"Fix the bug","prompt":"go"}`,
			header: "Fixer — Fix the bug", label: "Fixer: Fix the bug",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			item := agentItem(t, chiefTaskMessage(tc.session, tc.input), ToolItemOptions{ChiefSessionID: "chief"})

			require.Contains(t, ansi.Strip(item.Render(120)), tc.header)
			require.Equal(t, tc.label, item.AgentDrillInLabel())
		})
	}
}

func TestTaskCardsOutsideAChiefWindowKeepTheirType(t *testing.T) {
	t.Parallel()
	item := agentItem(t, chiefTaskMessage("s1", `{"resume":"fixer-3a2f","prompt":"more"}`), ToolItemOptions{})

	require.Contains(t, ansi.Strip(item.Render(120)), "Fixer")
	require.Equal(t, "Fixer", item.AgentDrillInLabel())
}
