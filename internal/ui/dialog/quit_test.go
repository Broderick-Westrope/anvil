package dialog

import (
	"slices"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

func TestQuit_LinesListBackgroundTasks(t *testing.T) {
	t.Parallel()
	s := styles.TokyoNight()

	q := NewQuit(&common.Common{Styles: &s}, "A saved pre-branch draft will be lost.", []string{"fixer-3a2f: fix the bug (running 4m)"}, nil)
	require.Equal(t, []string{
		"A saved pre-branch draft will be lost.",
		"",
		"These background subagents will be interrupted:",
		"• fixer-3a2f: fix the bug (running 4m)",
		"Each one's parent gets a notice saying how to resume it.",
	}, q.warningLines())

	q = NewQuit(&common.Common{Styles: &s}, "", nil, nil)
	require.Empty(t, q.warningLines())
}

func TestQuit_LinesListBackgroundTasksThatKeepRunning(t *testing.T) {
	t.Parallel()
	s := styles.TokyoNight()

	q := NewQuit(&common.Common{Styles: &s}, "1 parked item will be lost.", nil, []string{"tooling-t90: build the lead page (running 4m)"})
	require.Equal(t, []string{
		"1 parked item will be lost.",
		"",
		"These background subagents keep running on the host:",
		"• tooling-t90: build the lead page (running 4m)",
	}, q.warningLines())

	q = NewQuit(&common.Common{Styles: &s}, "", nil, []string{"tooling-t90: build the lead page (running 4m)"})
	require.Equal(t, []string{
		"These background subagents keep running on the host:",
		"• tooling-t90: build the lead page (running 4m)",
	}, q.warningLines())
}

func TestQuit_DrawSeparatesEachBlockWithOneBlankLine(t *testing.T) {
	t.Parallel()
	s := styles.TokyoNight()
	tasks := []string{"fixer-3a2f: fix the bug (running 4m)"}

	tests := map[string]struct {
		warning string
		tasks   []string
		// rows maps text to its row below the question.
		rows map[string]int
	}{
		"nothing to lose": {rows: map[string]int{"Yep!": 2}},
		"background tasks": {
			tasks: tasks,
			rows:  map[string]int{"These background subagents": 2, "• fixer-3a2f": 3},
		},
		"draft and background tasks": {
			warning: "A saved pre-branch draft will be lost.",
			tasks:   tasks,
			rows:    map[string]int{"A saved pre-branch draft": 2, "These background subagents": 4},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := NewQuit(&common.Common{Styles: &s}, tc.warning, tc.tasks, nil)

			rows := strings.Split(screenText(drawMouseDialog(q)), "\n")

			question := slices.IndexFunc(rows, func(row string) bool {
				return strings.Contains(row, "Are you sure you want to quit?")
			})
			require.GreaterOrEqual(t, question, 0)
			for text, offset := range tc.rows {
				require.Contains(t, rows[question+offset], text)
			}
		})
	}
}
