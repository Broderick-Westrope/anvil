package dialog

import (
	"fmt"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
)

// QuitJobsID is the identifier for the quit dialog about a host's jobs.
const QuitJobsID = "quit_jobs"

// ActionQuitJobs answers the quit dialog about a host's shell jobs: keep
// them running after the window quits, or stop them.
type ActionQuitJobs struct {
	Keep bool
}

// QuitJobs asks the host's last window, as it quits, whether to keep the
// host's shell jobs running or stop them.
type QuitJobs struct {
	com        *common.Common
	jobs       []string
	selectKeep bool
	keyMap     struct {
		LeftRight,
		EnterSpace,
		Keep,
		Stop,
		Tab,
		Close key.Binding
	}
}

var _ Dialog = (*QuitJobs)(nil)

// NewQuitJobs creates the dialog for the jobs labelled jobs, with stop
// selected.
func NewQuitJobs(com *common.Common, jobs []string) *QuitJobs {
	q := &QuitJobs{com: com, jobs: jobs}
	q.keyMap.LeftRight = key.NewBinding(
		key.WithKeys("left", "right"),
		key.WithHelp("←/→", "switch options"),
	)
	q.keyMap.EnterSpace = key.NewBinding(
		key.WithKeys("enter", " "),
		key.WithHelp("enter/space", "confirm"),
	)
	q.keyMap.Keep = key.NewBinding(
		key.WithKeys("k", "K"),
		key.WithHelp("k", "keep"),
	)
	q.keyMap.Stop = key.NewBinding(
		key.WithKeys("s", "S"),
		key.WithHelp("s", "stop"),
	)
	q.keyMap.Tab = key.NewBinding(
		key.WithKeys("tab"),
		key.WithHelp("tab", "switch options"),
	)
	q.keyMap.Close = CloseKey
	return q
}

// ID implements [Dialog].
func (*QuitJobs) ID() string {
	return QuitJobsID
}

// HandleMsg implements [Dialog].
func (q *QuitJobs) HandleMsg(msg tea.Msg) Action {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	switch {
	case key.Matches(keyMsg, q.keyMap.LeftRight, q.keyMap.Tab):
		q.selectKeep = !q.selectKeep
	case key.Matches(keyMsg, q.keyMap.EnterSpace):
		return ActionQuitJobs{Keep: q.selectKeep}
	case key.Matches(keyMsg, q.keyMap.Keep):
		return ActionQuitJobs{Keep: true}
	case key.Matches(keyMsg, q.keyMap.Stop):
		return ActionQuitJobs{Keep: false}
	case key.Matches(keyMsg, q.keyMap.Close):
		return ActionClose{}
	}
	return nil
}

// lines returns the dialog's text, one entry per line.
func (q *QuitJobs) lines() []string {
	lines := []string{fmt.Sprintf("Keep %s running in the background, or stop them?", common.Count(len(q.jobs), "job")), ""}
	return append(lines, bulletList(q.jobs)...)
}

// Draw implements [Dialog].
func (q *QuitJobs) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	buttons := common.ButtonGroup(q.com.Styles, []common.ButtonOpts{
		{Text: "Stop", Selected: !q.selectKeep, Padding: 3},
		{Text: "Keep", Selected: q.selectKeep, Padding: 3},
	}, " ")
	body := lipgloss.JoinVertical(lipgloss.Left, q.lines()...)
	content := q.com.Styles.Dialog.Quit.Content.Render(lipgloss.JoinVertical(lipgloss.Center, body, "", buttons))
	frameStyle := q.com.Styles.Dialog.Quit.Frame
	if area.Dx()-frameStyle.GetHorizontalBorderSize() < lipgloss.Width(content) {
		frameStyle = frameStyle.Padding(1, 0)
	}
	DrawCenter(scr, area, frameStyle.Render(content))
	return nil
}

// ShortHelp implements [help.KeyMap].
func (q *QuitJobs) ShortHelp() []key.Binding {
	return []key.Binding{q.keyMap.LeftRight, q.keyMap.EnterSpace}
}

// FullHelp implements [help.KeyMap].
func (q *QuitJobs) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{q.keyMap.LeftRight, q.keyMap.EnterSpace, q.keyMap.Keep, q.keyMap.Stop},
		{q.keyMap.Tab, q.keyMap.Close},
	}
}
