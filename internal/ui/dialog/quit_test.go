package dialog

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

func TestQuit_LinesListBackgroundTasks(t *testing.T) {
	t.Parallel()
	s := styles.TokyoNight()

	q := NewQuit(&common.Common{Styles: &s}, "A saved pre-branch draft will be lost.", []string{"fixer-3a2f: fix the bug (running 4m)"})
	require.Equal(t, []string{
		"A saved pre-branch draft will be lost.",
		"",
		"These background subagents will be interrupted:",
		"• fixer-3a2f: fix the bug (running 4m)",
		"Each one's parent gets a notice saying how to resume it.",
	}, q.warningLines())

	q = NewQuit(&common.Common{Styles: &s}, "", nil)
	require.Empty(t, q.warningLines())
}
