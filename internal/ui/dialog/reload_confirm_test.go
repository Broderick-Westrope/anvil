package dialog

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

func newTestReloadConfirm(jobs []string, attachments bool) *ReloadConfirm {
	return newTestReloadConfirmWithTasks(jobs, nil, attachments)
}

func newTestReloadConfirmWithTasks(jobs, tasks []string, attachments bool) *ReloadConfirm {
	s := styles.TokyoNight()
	return NewReloadConfirm(&common.Common{Styles: &s}, "v2.0.0", ReloadLosses{Jobs: jobs, Tasks: tasks, Attachments: attachments})
}

func TestReloadConfirm_Lines(t *testing.T) {
	t.Parallel()

	r := newTestReloadConfirm([]string{"sleep 300", "npm run dev", "go test ./...", "tail -f log", "watch"}, true)
	require.Equal(t, []string{
		"Reload onto anvil v2.0.0?",
		"",
		"These background jobs will be stopped:",
		"• sleep 300",
		"• npm run dev",
		"• go test ./...",
		"+2 more",
		"",
		"Attachments will be dropped.",
	}, r.lines())

	r = newTestReloadConfirm(nil, true)
	require.Equal(t, []string{"Reload onto anvil v2.0.0?", "", "Attachments will be dropped."}, r.lines())

	r = newTestReloadConfirm([]string{"one"}, false)
	require.Equal(t, []string{"Reload onto anvil v2.0.0?", "", "These background jobs will be stopped:", "• one"}, r.lines())
}

func TestReloadConfirm_LinesWithBackgroundTasks(t *testing.T) {
	t.Parallel()

	r := newTestReloadConfirmWithTasks([]string{"sleep 300"}, []string{"fixer-3a2f: fix the bug (running 4m)"}, false)
	require.Equal(t, []string{
		"Reload onto anvil v2.0.0?",
		"",
		"These background jobs will be stopped:",
		"• sleep 300",
		"",
		"These background subagents will be interrupted,",
		"even if the reload fails:",
		"• fixer-3a2f: fix the bug (running 4m)",
		"Each one's parent gets a notice saying how to resume it.",
	}, r.lines())
}

func TestReloadConfirm_Keys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		keys []tea.KeyPressMsg
		want Action
	}{
		{"enter defaults to cancel", []tea.KeyPressMsg{enterKey()}, ActionReloadInstanceCancel{}},
		{"tab then enter confirms", []tea.KeyPressMsg{tabKey(), enterKey()}, ActionReloadInstanceConfirm{}},
		{"y confirms", []tea.KeyPressMsg{{Code: 'y', Text: "y"}}, ActionReloadInstanceConfirm{}},
		{"n cancels", []tea.KeyPressMsg{{Code: 'n', Text: "n"}}, ActionReloadInstanceCancel{}},
		{"esc cancels", []tea.KeyPressMsg{escKey()}, ActionReloadInstanceCancel{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newTestReloadConfirm([]string{"sleep 300"}, false)
			var got Action
			for _, k := range tt.keys {
				got = r.HandleMsg(k)
			}
			require.Equal(t, tt.want, got)
		})
	}
}

func TestReloadConfirm_QueueLosses(t *testing.T) {
	t.Parallel()

	s := styles.TokyoNight()
	r := NewReloadConfirm(&common.Common{Styles: &s}, "v2.0.0", ReloadLosses{Queued: 2, ParkedAttachments: []string{"shot.png"}})
	require.Equal(t, []string{
		"Reload onto anvil v2.0.0?",
		"",
		"2 queued prompts will come back parked.",
		"",
		"Parked prompts keep their text but lose these files (one that was only a file goes):",
		"• shot.png",
	}, r.lines())
}

func TestReloadConfirm_AHostRestartNamesNoVersion(t *testing.T) {
	t.Parallel()
	s := styles.TokyoNight()
	r := NewReloadConfirm(&common.Common{Styles: &s}, "", ReloadLosses{Jobs: []string{"dev server"}})

	require.Equal(t, []string{"Restart Anvil on its new binary?", "", "These background jobs will be stopped:", "• dev server"}, r.lines())
}
