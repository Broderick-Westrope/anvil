package chat

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func TestViewSkillCopyStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, want string
	}{
		{"hook prepared", `{"skill_name":"tally-go","file_path":"/resolved/tally-go/SKILL.md"}`, "**Skill:** tally-go"},
		{"invalid JSON", `{"skill_name":"tally-go"`, ""},
		{"rejected pagination", `{"skill_name":"tally-go","limit":10,"offset":2}`, "**Skill:** tally-go"},
		{"neither selector", `{}`, ""},
		{"neither selector with pagination", `{"limit":10,"offset":2}`, ""},
		{"path pagination", `{"file_path":"main.go","limit":10,"offset":2}`, "**File:** main.go\n**Limit:** 10\n**Offset:** 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item := &baseToolMessageItem{toolCall: message.ToolCall{Name: tools.ViewToolName, Input: tc.input}}
			want := "## View Tool Call\n\n"
			if tc.want != "" {
				want += "### Parameters:\n\n" + tc.want + "\n\n"
			}
			want += "### Status:\n\nPending..."
			require.Equal(t, want, item.formatToolForCopy())
		})
	}
}
