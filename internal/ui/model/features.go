package model

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
)

// feature is a fork feature that owns its state and plugs into UI's
// dispatchers through this surface instead of adding cases to them. UI
// decides when each method is called; features are not tea.Models. See
// "Feature routing" in internal/ui/AGENTS.md and
// docs/adr/0003-ui-complexity.md.
type feature interface {
	// Observe sees every message except keys, pastes and mouse events
	// before update runs, and never claims one. It sees UI as it was
	// before the upstream case ran, so use it for messages upstream
	// handles too. The commands it returns are batched with update's
	// result, so they survive update's early returns.
	Observe(msg tea.Msg) tea.Cmd
	// HandleMsg is offered messages no update case handled (update's
	// default arm), before they go to the dialog. Reporting true claims
	// the message; claim only the feature's own message types.
	HandleMsg(msg tea.Msg) (tea.Cmd, bool)
	// HandleKey is offered keys no global key binding matched, from every
	// focus state. A global binding that matches but whose condition
	// fails still blocks it. Reporting true claims the key.
	HandleKey(msg tea.KeyPressMsg) (tea.Cmd, bool)
	// HandleAction is offered each dialog action before the action
	// switch. Reporting true claims the action. A feature closes the
	// dialogs its own actions came from.
	HandleAction(action dialog.Action) (tea.Cmd, bool)
}

// footerView is a footer's rendering, built from one view-model so its
// height and its rendering can't disagree.
type footerView interface {
	// Lines is the number of rows, whatever the width.
	Lines() int
	// Render returns exactly Lines() lines, each truncated to width and
	// one row tall, so multi-line text is cut at its first line.
	Render(width int) string
}

// preemptInputFeature is offered key presses and pastes before Esc, focus
// and paste dispatch, once no dialog is open. Use it only for input
// surfaces that must own input the chat or editor would otherwise take.
type preemptInputFeature interface {
	PreemptInput(msg tea.Msg) (tea.Cmd, bool)
}

// drillInFooterFeature draws a footer under a drilled-in chat.
type drillInFooterFeature interface {
	// DrillInFooter returns the footer, or nil when it has none. It's
	// called while rendering and laying out, so it must only read state.
	DrillInFooter() footerView
}

// headerChipsFeature contributes state chips to the header, or to the row
// under the sidebar's logo when the sidebar replaces the header.
type headerChipsFeature interface {
	// HeaderChips returns chips, most important first; the header drops
	// unpinned ones from the end as it narrows. It's called while rendering
	// and laying out, so it must only read state.
	HeaderChips() []headerChip
}

// helpFeature contributes key bindings to the full help's main column.
type helpFeature interface {
	HelpBindings() []key.Binding
}

// paletteFeature contributes entries to the command palette.
type paletteFeature interface {
	PaletteEntries() []*dialog.CommandItem
}

// cancelFeature can claim the cancel keys (esc, and ctrl+c on an empty
// composer) before UI cancels a busy agent, for work of its own that
// makes the agent look busy.
type cancelFeature interface {
	// Cancel cancels the feature's work and reports true, or reports
	// false when it has nothing to cancel.
	Cancel() (tea.Cmd, bool)
}

// navigationGuard can refuse anything that moves the session's leaf: a
// rewind, a return to the pre-branch conversation, and the model and
// reasoning metadata writes.
type navigationGuard interface {
	// BlockNavigation returns the command that explains why the move is
	// refused, or nil to allow it.
	BlockNavigation() tea.Cmd
}

// drillInFeature hears which drill-in is on top, in the same Update that
// changes it, whatever the message (including the keys that go back).
type drillInFeature interface {
	// DrillInChanged is called with the chat of the drill-in now on top,
	// or nil when none is open.
	DrillInChanged(top *Chat) tea.Cmd
}

// features is UI's ordered registry of features, registered in New.
// Order is precedence: the first feature to claim a message, key or
// action wins.
type features struct {
	all      []feature
	palettes []paletteFeature
	helps    []helpFeature
	preempts []preemptInputFeature
	footers  []drillInFooterFeature
	chips    []headerChipsFeature
	// footerLines is the drill-in footer's height as last laid out.
	footerLines int
	// calls is the task call tracker, which UI asks directly.
	calls *subagentCalls
	// leads is the chief window's leads and asks, which the host reads for
	// the composer and the pills.
	leads   *leadsFeature
	cancels []cancelFeature
	guards  []navigationGuard
	drills  []drillInFeature
	// top is the drill-in the drill features last heard of.
	top *Chat
}

// register adds f, and the optional surfaces it implements, after the
// features already registered.
func (fs *features) register(f feature) {
	fs.all = append(fs.all, f)
	if p, ok := f.(paletteFeature); ok {
		fs.palettes = append(fs.palettes, p)
	}
	if h, ok := f.(helpFeature); ok {
		fs.helps = append(fs.helps, h)
	}
	if c, ok := f.(cancelFeature); ok {
		fs.cancels = append(fs.cancels, c)
	}
	if g, ok := f.(navigationGuard); ok {
		fs.guards = append(fs.guards, g)
	}
	if d, ok := f.(drillInFeature); ok {
		fs.drills = append(fs.drills, d)
	}
	if p, ok := f.(preemptInputFeature); ok {
		fs.preempts = append(fs.preempts, p)
	}
	if d, ok := f.(drillInFooterFeature); ok {
		fs.footers = append(fs.footers, d)
	}
	if c, ok := f.(headerChipsFeature); ok {
		fs.chips = append(fs.chips, c)
	}
	if c, ok := f.(*subagentCalls); ok {
		fs.calls = c
	}
	if l, ok := f.(*leadsFeature); ok {
		fs.leads = l
	}
}

func (fs *features) preemptInput(msg tea.Msg) (tea.Cmd, bool) {
	for _, f := range fs.preempts {
		if cmd, ok := f.PreemptInput(msg); ok {
			return cmd, true
		}
	}
	return nil, false
}

// helpBindings is every feature's help bindings, in registration order.
func (fs *features) helpBindings() []key.Binding {
	var binds []key.Binding
	for _, f := range fs.helps {
		binds = append(binds, f.HelpBindings()...)
	}
	return binds
}

// cancel offers the cancel keys to the features; the first to claim
// them wins.
func (fs *features) cancel() (tea.Cmd, bool) {
	for _, f := range fs.cancels {
		if cmd, ok := f.Cancel(); ok {
			return cmd, true
		}
	}
	return nil, false
}

// drillInFooter returns the first footer a feature has for the drilled-in
// chat, or nil.
func (fs *features) drillInFooter() footerView {
	for _, f := range fs.footers {
		if v := f.DrillInFooter(); v != nil {
			return v
		}
	}
	return nil
}

// headerChips is every feature's header chips, in registration order.
func (fs *features) headerChips() []headerChip {
	var chips []headerChip
	for _, f := range fs.chips {
		chips = append(chips, f.HeaderChips()...)
	}
	return chips
}

// blockNavigation returns the first feature's refusal of a rewind, or
// nil.
func (fs *features) blockNavigation() tea.Cmd {
	for _, f := range fs.guards {
		if cmd := f.BlockNavigation(); cmd != nil {
			return cmd
		}
	}
	return nil
}

// layoutFooter records drillInFooter's height for the layout, so drawing
// uses the height the chat was sized with even if the footer has changed
// since.
func (fs *features) layoutFooter() {
	fs.footerLines = 0
	if v := fs.drillInFooter(); v != nil {
		fs.footerLines = v.Lines()
	}
}

// drillInFooterLines is the drill-in footer's height as last laid out.
func (fs *features) drillInFooterLines() int { return fs.footerLines }

// drillInTop tells the drill features when top is a different drill-in
// from the last one they heard of.
func (fs *features) drillInTop(top *Chat) tea.Cmd {
	if top == fs.top {
		return nil
	}
	fs.top = top
	var cmds []tea.Cmd
	for _, f := range fs.drills {
		cmds = append(cmds, f.DrillInChanged(top))
	}
	return tea.Batch(cmds...)
}

// isInput reports whether msg is keyboard, paste or mouse input, which
// features only ever get through HandleKey.
func isInput(msg tea.Msg) bool {
	switch msg.(type) {
	case tea.KeyMsg, tea.PasteMsg, tea.PasteStartMsg, tea.PasteEndMsg,
		tea.MouseMsg, common.CoalescedWheelMsg:
		return true
	}
	return false
}

func (fs *features) observe(msg tea.Msg) tea.Cmd {
	if isInput(msg) {
		return nil
	}
	var cmds []tea.Cmd
	for _, f := range fs.all {
		if cmd := f.Observe(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

func (fs *features) handleMsg(msg tea.Msg) (tea.Cmd, bool) {
	if isInput(msg) {
		return nil, false
	}
	for _, f := range fs.all {
		if cmd, ok := f.HandleMsg(msg); ok {
			return cmd, true
		}
	}
	return nil, false
}

func (fs *features) handleKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	for _, f := range fs.all {
		if cmd, ok := f.HandleKey(msg); ok {
			return cmd, true
		}
	}
	return nil, false
}

// handleAction offers action to the features.
func (fs *features) handleAction(action dialog.Action) (tea.Cmd, bool) {
	for _, f := range fs.all {
		if cmd, ok := f.HandleAction(action); ok {
			return cmd, true
		}
	}
	return nil, false
}

func (fs *features) paletteEntries() []*dialog.CommandItem {
	var items []*dialog.CommandItem
	for _, f := range fs.palettes {
		items = append(items, f.PaletteEntries()...)
	}
	return items
}
