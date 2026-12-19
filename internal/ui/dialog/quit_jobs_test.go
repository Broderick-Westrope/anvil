package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
)

func newTestQuitJobs() *QuitJobs {
	s := styles.TokyoNight()
	return NewQuitJobs(&common.Common{Styles: &s}, []string{"npm run dev", "tail -f log"})
}

func TestQuitJobsAsksToKeepOrStopEachJob(t *testing.T) {
	t.Parallel()

	require.Equal(t, []string{
		"Keep 2 jobs running in the background, or stop them?",
		"",
		"• npm run dev",
		"• tail -f log",
	}, newTestQuitJobs().lines())
}

func TestQuitJobsAnswers(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		keys []tea.KeyPressMsg
		want Action
	}{
		"enter stops them by default": {keys: []tea.KeyPressMsg{{Code: tea.KeyEnter}}, want: ActionQuitJobs{Keep: false}},
		"k keeps them":                {keys: []tea.KeyPressMsg{{Code: 'k', Text: "k"}}, want: ActionQuitJobs{Keep: true}},
		"s stops them":                {keys: []tea.KeyPressMsg{{Code: 's', Text: "s"}}, want: ActionQuitJobs{Keep: false}},
		"switching then enter keeps":  {keys: []tea.KeyPressMsg{{Code: tea.KeyTab}, {Code: tea.KeyEnter}}, want: ActionQuitJobs{Keep: true}},
		"esc goes back":               {keys: []tea.KeyPressMsg{{Code: tea.KeyEscape}}, want: ActionClose{}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newTestQuitJobs()
			var got Action
			for _, k := range tc.keys {
				got = q.HandleMsg(k)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestQuitJobsDropsItsSidePaddingOnlyWhenItWouldNotFit(t *testing.T) {
	t.Parallel()
	q := newTestQuitJobs()
	question := q.lines()[0]
	// The frame's rounded border and side padding take 3 columns a side.
	fits := ansi.StringWidth(question) + 6
	tests := map[string]struct {
		width int
		want  string
	}{
		"room for the padding":    {width: fits, want: "│  " + question + "  │"},
		"no room for the padding": {width: fits - 1, want: "│" + question + "│"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scr := uv.NewScreenBuffer(tc.width, 20)
			q.Draw(scr, image.Rect(0, 0, tc.width, 20))

			require.Contains(t, ansi.Strip(scr.Render()), tc.want)
		})
	}
}
