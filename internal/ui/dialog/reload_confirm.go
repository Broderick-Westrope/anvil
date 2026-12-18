package dialog

import (
	"fmt"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
)

// ReloadConfirmID is the identifier for the reload confirmation dialog.
const ReloadConfirmID = "reload_confirm"

// ReloadLosses is what a reload loses or changes: running background jobs
// are stopped, background subagents are interrupted, the editor's
// attachments and parked prompts' files are dropped, and prompts left
// queued (paused) on idle sessions come back as parked prompts.
type ReloadLosses struct {
	Jobs []string
	// Tasks labels the running background task calls.
	Tasks             []string
	Attachments       bool
	Queued            int
	ParkedAttachments []string
}

// ReloadConfirm asks before /reload-instance loses work.
type ReloadConfirm struct {
	com        *common.Common
	version    string
	losses     ReloadLosses
	selectedNo bool
	keyMap     struct {
		LeftRight,
		EnterSpace,
		Yes,
		No,
		Tab,
		Close key.Binding
	}
}

var _ Dialog = (*ReloadConfirm)(nil)

// NewReloadConfirm creates the confirmation for reloading onto version,
// listing what the reload loses.
func NewReloadConfirm(com *common.Common, version string, losses ReloadLosses) *ReloadConfirm {
	r := &ReloadConfirm{
		com:     com,
		version: version,
		losses:  losses,
		// Default to Cancel: confirming loses work, so a stray enter must
		// not do that.
		selectedNo: true,
	}
	r.keyMap.LeftRight = key.NewBinding(
		key.WithKeys("left", "right"),
		key.WithHelp("←/→", "switch options"),
	)
	r.keyMap.EnterSpace = key.NewBinding(
		key.WithKeys("enter", " "),
		key.WithHelp("enter/space", "confirm"),
	)
	r.keyMap.Yes = key.NewBinding(
		key.WithKeys("y", "Y"),
		key.WithHelp("y/Y", "reload"),
	)
	r.keyMap.No = key.NewBinding(
		key.WithKeys("n", "N"),
		key.WithHelp("n/N", "cancel"),
	)
	r.keyMap.Tab = key.NewBinding(
		key.WithKeys("tab"),
		key.WithHelp("tab", "switch options"),
	)
	r.keyMap.Close = CloseKey
	return r
}

// ID implements [Dialog].
func (*ReloadConfirm) ID() string {
	return ReloadConfirmID
}

// HandleMsg implements [Dialog].
func (r *ReloadConfirm) HandleMsg(msg tea.Msg) Action {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	switch {
	case key.Matches(keyMsg, r.keyMap.LeftRight, r.keyMap.Tab):
		r.selectedNo = !r.selectedNo
	case key.Matches(keyMsg, r.keyMap.EnterSpace):
		if r.selectedNo {
			return ActionReloadInstanceCancel{}
		}
		return ActionReloadInstanceConfirm{}
	case key.Matches(keyMsg, r.keyMap.Yes):
		return ActionReloadInstanceConfirm{}
	case key.Matches(keyMsg, r.keyMap.No, r.keyMap.Close):
		return ActionReloadInstanceCancel{}
	}
	return nil
}

// lines returns the dialog's text, one entry per line.
func (r *ReloadConfirm) lines() []string {
	lines := []string{fmt.Sprintf("Reload onto anvil %s?", r.version)}
	if r.version == "" {
		// A host checks its own new binary, so its version isn't known here.
		lines[0] = "Restart Anvil on its new binary?"
	}
	if len(r.losses.Jobs) > 0 {
		lines = append(lines, "", "These background jobs will be stopped:")
		lines = append(lines, bulletList(r.losses.Jobs)...)
	}
	if len(r.losses.Tasks) > 0 {
		lines = append(lines, "", "These background subagents will be interrupted,", "even if the reload fails:")
		lines = append(lines, bulletList(r.losses.Tasks)...)
		lines = append(lines, backgroundTaskResumeHint)
	}
	if r.losses.Attachments {
		lines = append(lines, "", "Attachments will be dropped.")
	}
	if q := r.losses.Queued; q > 0 {
		lines = append(lines, "", common.Count(q, "queued prompt")+" will come back parked.")
	}
	if files := r.losses.ParkedAttachments; len(files) > 0 {
		lines = append(lines, "", "Parked prompts keep their text but lose these files (one that was only a file goes):")
		lines = append(lines, bulletList(files)...)
	}
	return lines
}

// Draw implements [Dialog].
func (r *ReloadConfirm) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	baseStyle := r.com.Styles.Dialog.Quit.Content
	buttons := common.ButtonGroup(r.com.Styles, []common.ButtonOpts{
		{Text: "Reload", Selected: !r.selectedNo, Padding: 3},
		{Text: "Cancel", Selected: r.selectedNo, Padding: 3},
	}, " ")
	body := lipgloss.JoinVertical(lipgloss.Left, r.lines()...)
	content := baseStyle.Render(lipgloss.JoinVertical(lipgloss.Center, body, "", buttons))

	frameStyle := r.com.Styles.Dialog.Quit.Frame
	if area.Dx()-frameStyle.GetHorizontalBorderSize() < lipgloss.Width(content) {
		frameStyle = frameStyle.Padding(1, 0)
	}
	DrawCenter(scr, area, frameStyle.Render(content))
	return nil
}

// ShortHelp implements [help.KeyMap].
func (r *ReloadConfirm) ShortHelp() []key.Binding {
	return []key.Binding{r.keyMap.LeftRight, r.keyMap.EnterSpace}
}

// FullHelp implements [help.KeyMap].
func (r *ReloadConfirm) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{r.keyMap.LeftRight, r.keyMap.EnterSpace, r.keyMap.Yes, r.keyMap.No},
		{r.keyMap.Tab, r.keyMap.Close},
	}
}
