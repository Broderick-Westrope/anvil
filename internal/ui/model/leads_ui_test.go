package model

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// chiefUIWorkspace is a chief window over sess-1 with leads.
type chiefUIWorkspace struct {
	*compactWorkspace
	leads *leadsFake
}

func (w chiefUIWorkspace) ChiefSessionID() string { return w.leads.chief }

func (w chiefUIWorkspace) ChiefLeads(ctx context.Context, id string) ([]workspace.ChiefLead, error) {
	return w.leads.ChiefLeads(ctx, id)
}

func (w chiefUIWorkspace) ChiefAsks(ctx context.Context, id string) ([]session.LeadQuestion, error) {
	return w.leads.ChiefAsks(ctx, id)
}

func (w chiefUIWorkspace) MarkLeadViewed(ctx context.Context, id string) error {
	return w.leads.MarkLeadViewed(ctx, id)
}

func (w chiefUIWorkspace) AgentIsSessionBusy(id string) bool { return w.leads.AgentIsSessionBusy(id) }

func (chiefUIWorkspace) ParseAgentToolSessionID(string) (string, string, bool) { return "", "", false }
func (chiefUIWorkspace) AgentSubagentRunning(string) bool                      { return true }

// newChiefUI is a UI with the sidebar shown, in a chief window over sess-1
// whose leads are loaded.
func newChiefUI(t *testing.T, chief string, leads ...session.ChiefLead) (*UI, *leadsFeature) {
	t.Helper()
	u, cw := newSidebarUI(t, uiFocusMain)
	cw.cfg.Options = &config.Options{TUI: &config.TUIOptions{}}
	ws := chiefUIWorkspace{compactWorkspace: cw, leads: &leadsFake{chief: chief, leads: leads}}
	u.com.Workspace = ws
	u.status = NewStatus(u.com, u)
	f := newLeadsFeature(uiHost{u}, u.com, ws)
	f.after = func(time.Duration, tea.Msg) tea.Cmd { return nil }
	u.features.register(f)
	if chief != "" {
		u.Update(f.load()())
	}
	u.updateLayoutAndSize()
	return u, f
}

func viewLines(u *UI) []string {
	return strings.Split(ansi.Strip(u.View().Content), "\n")
}

// sidebarLines draws only the sidebar, its content scrolled by offset.
func sidebarLines(u *UI, offset int) []string {
	u.updateSidebarScrollState()
	u.sidebarOffset = offset
	area := u.layout.sidebar
	scr := uv.NewScreenBuffer(area.Max.X, area.Max.Y)
	u.drawSidebar(scr, area)
	return strings.Split(ansi.Strip(scr.Render()), "\n")
}

func TestChiefSidebarShowsTheChipsUnderTheLogoWhileItScrolls(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "sess-1", askingLead("a", "Fix the leak", "Which branch?"), runningLead("b", "Tidy docs"))

	rowOf := func(lines []string, text string) int {
		for i, line := range lines {
			if strings.Contains(line, text) {
				return i
			}
		}
		return -1
	}
	top := sidebarLines(u, 0)
	row := rowOf(top, "? 1  ● 1")
	require.Positive(t, row, "the chips show in the sidebar")
	require.Greater(t, rowOf(top, "LSPs"), row, "above the content")

	scrolled := sidebarLines(u, 2)
	require.Equal(t, row, rowOf(scrolled, "? 1  ● 1"), "the chips stay put as the content scrolls")
	require.Equal(t, rowOf(top, "LSPs")-2, rowOf(scrolled, "LSPs"), "while the content moves")
}

func TestNonChiefSidebarShowsNoChips(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "", askingLead("a", "Fix the leak", "Which branch?"))

	require.NotContains(t, strings.Join(viewLines(u), "\n"), "? 1")
}

func TestCtrlXOpensTheLeadsPanelFromADrilledInLead(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "sess-1", runningLead("a", "Fix the leak"), runningLead("b", "Tidy docs"))
	u.drillStack = append(u.drillStack, drillInEntry{sessionID: "a", chat: NewChat(u.com), label: "Fix the leak"})
	u.updateLayoutAndSize()

	u.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.True(t, u.dialog.ContainsDialog(dialog.LeadsID), "ctrl+x reaches the panel with no composer focused")
	require.Contains(t, strings.Join(viewLines(u), "\n"), "› ● Fix the leak", "the lead on screen is marked")

	u.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.False(t, u.dialog.ContainsDialog(dialog.LeadsID))
	require.False(t, u.isDrilledIn(), "the open drill-in closes first")
	var drill util.AgentDrillInMsg
	for _, msg := range cmdMsgs(cmd) {
		if d, ok := msg.(util.AgentDrillInMsg); ok {
			drill = d
		}
	}
	require.Equal(t, "b", drill.SessionID)
	require.Equal(t, "Tidy docs", drill.Label)
}

func TestCtrlXTogglesTheLeadsPanel(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "sess-1", runningLead("a", "Fix the leak"))

	u.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.True(t, u.dialog.ContainsDialog(dialog.LeadsID))
	u.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.False(t, u.dialog.ContainsDialog(dialog.LeadsID))
}

func TestChiefBreadcrumbNamesTheChief(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "sess-1", runningLead("a", "Fix the leak"))
	u.drillStack = append(u.drillStack, drillInEntry{sessionID: "a", chat: NewChat(u.com), label: "Fix the leak"})

	require.Equal(t, " Chief › Fix the leak", ansi.Strip(u.renderBreadcrumb(80)))
}

func TestBreadcrumbOutsideAChiefWindowStaysMain(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "")
	u.drillStack = append(u.drillStack, drillInEntry{sessionID: "a", chat: NewChat(u.com), label: "Fixer: Fix the leak"})

	require.Equal(t, " Main > Fixer: Fix the leak", ansi.Strip(u.renderBreadcrumb(80)))
}

func TestChiefTaskCardsAreLabelledLead(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.ws.chief = "sess-1"
	call := message.Message{ID: "m1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "c1", Name: agent.TaskToolName, Input: `{"description":"Fix HERDR env leak","prompt":"go","command":"build"}`, Finished: true},
	}}

	f.u.Update(created("sess-1", call))

	item, ok := f.u.chat.MessageItem("c1").(*chat.AgentToolMessageItem)
	require.True(t, ok)
	require.Contains(t, ansi.Strip(item.Render(120)), "Lead — Fix HERDR env leak /build")
}

func TestLeftFromALeadReturnsTypingToTheChiefsEditor(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "sess-1", runningLead("a", "Fix the leak"))
	u.drillStack = append(u.drillStack, drillInEntry{sessionID: "a", chat: NewChat(u.com), label: "Fix the leak"})
	u.updateLayoutAndSize()

	u.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.False(t, u.isDrilledIn())
	require.Equal(t, uiFocusEditor, u.focus, "B and the other chat keys mustn't branch or open files from here")
	require.True(t, u.textarea.Focused())
}

func TestLeftFromASubagentOutsideAChiefWindowKeepsTheChatFocused(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "")
	u.drillStack = append(u.drillStack, drillInEntry{sessionID: "a", chat: NewChat(u.com), label: "Fix the leak"})
	u.updateLayoutAndSize()

	u.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.False(t, u.isDrilledIn())
	require.Equal(t, uiFocusMain, u.focus)
}

func TestTheComposerReadsTheLeadsFeaturesRows(t *testing.T) {
	t.Parallel()
	u, _ := newChiefUI(t, "sess-1", askingLead("a", "Fix the leak", "Which branch?"))

	lead, ok := uiHost{u}.ChiefLead("a")
	require.True(t, ok)
	require.Equal(t, "Fix the leak", lead.Title)
	_, ok = uiHost{u}.ChiefLead("b")
	require.False(t, ok)
}
