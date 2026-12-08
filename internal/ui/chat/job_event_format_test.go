package chat

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// The agent writes notices with jobevents' headers; these tests keep the
// patterns that read them in step.

func TestTheLeadResultPatternReadsTheAgentsHeader(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		description string
		want        []string
	}{
		"with a description": {description: "Fix the leak", want: []string{"fix-it", `"Fix the leak"`}},
		"without one":        {want: []string{"fix-it", ""}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for state := range subagentEndStatus {
				header := jobevents.SubagentResultHeader("fix-it", "lead", tc.description, string(state))
				m := noticeLeadResultRe().FindStringSubmatch(header)
				require.NotNil(t, m, header)
				require.Equal(t, append(tc.want, string(state)), m[1:])
			}
		})
	}
	require.Nil(t, noticeLeadResultRe().FindStringSubmatch(
		jobevents.SubagentResultHeader("fixer-1", "fixer", "Fix it", string(session.SubagentCallCompleted))))
}

func TestTheQuestionPatternReadsTheAgentsHeader(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		command     string
		interactive bool
	}{
		"on a brief":                {},
		"on a command":              {command: "build"},
		"on an interactive command": {command: "grill", interactive: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			header := jobevents.QuestionHeader("fix-it", "Fix (the) leak", tc.command, tc.interactive, 12)
			require.True(t, noticeQuestionRe.MatchString(header), header)
		})
	}
}
