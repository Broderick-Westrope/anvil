package model

import (
	"cmp"
	"fmt"
	"image"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	mcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/logo"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/layout"
	"github.com/charmbracelet/x/ansi"
)

// modelInfo renders the current model information including reasoning
// settings and context usage/cost for the sidebar. When drilled in to a
// subagent session, stats and elapsed time for that session are appended.
func (m *UI) modelInfo(width int) string {
	model := m.selectedLargeModel()
	reasoningInfo := ""
	providerName := ""

	if model != nil {
		// Get provider name first.
		providerConfig, ok := m.com.Config().Providers.Get(model.ModelCfg.Provider)
		if ok {
			providerName = providerConfig.Name

			// Only check reasoning if model can reason.
			if model.CatwalkCfg.CanReason {
				if len(model.CatwalkCfg.ReasoningLevels) == 0 {
					if model.ModelCfg.Think {
						reasoningInfo = "Thinking On"
					} else {
						reasoningInfo = "Thinking Off"
					}
				} else {
					reasoningEffort := cmp.Or(model.ModelCfg.ReasoningEffort, model.CatwalkCfg.DefaultReasoningEffort)
					reasoningInfo = fmt.Sprintf("Reasoning %s", common.FormatReasoningEffort(reasoningEffort))
				}
			}
		}
	}

	// Use the drilled-in session's stats when applicable; fall back to root.
	activeSession := m.viewedSession()
	_, viewingSubagent := m.viewedSessionEntry()

	var modelContext *common.ModelContextInfo
	if model != nil && activeSession != nil {
		modelContext = &common.ModelContextInfo{
			ContextUsed:    activeSession.CompletionTokens + activeSession.PromptTokens,
			Cost:           activeSession.Cost,
			ModelContext:   model.CatwalkCfg.ContextWindow,
			EstimatedUsage: activeSession.EstimatedUsage,
		}
	}
	var modelName string
	if model != nil {
		modelName = model.CatwalkCfg.Name
	}

	// Build extra sidebar lines for drilled-in subagent sessions.
	var extraLines []string
	if viewingSubagent {
		t := m.com.Styles
		turns, toolCalls := m.viewedSessionStats()
		statsStr := t.ModelInfo.Stats.Render(fmt.Sprintf("%d turns · %d tools", turns, toolCalls))
		extraLines = append(extraLines, statsStr)

		// Compute elapsed time using the cached session timestamps.
		if activeSession != nil {
			var dur time.Duration
			if m.isViewedSubagentRunning() {
				dur = time.Since(time.Unix(activeSession.CreatedAt, 0))
			} else if activeSession.UpdatedAt > activeSession.CreatedAt {
				dur = time.Unix(activeSession.UpdatedAt, 0).Sub(time.Unix(activeSession.CreatedAt, 0))
			}
			if dur > 0 {
				elapsedStr := t.ModelInfo.Elapsed.Render(common.FormatDuration(dur))
				extraLines = append(extraLines, elapsedStr)
			}
		}
	}

	// Show a short, muted indicator when the runtime bouncer
	// is active. Nothing is added when it's off (or unconfigured, which
	// always reports off).
	if mode := m.com.Workspace.PermissionBouncerMode(); mode != permission.BouncerOff {
		extraLines = append(extraLines, m.com.Styles.ModelInfo.Stats.Render("bouncer:"+string(mode)))
	}

	return common.ModelInfo(m.com.Styles, modelName, providerName, reasoningInfo, modelContext, width, extraLines...)
}

// viewedSessionStats returns the turn and tool-call counts for the session
// currently shown in the chat pane, counted from its chat. A drilled-in
// subagent's chat is its whole session, while its task item counts only
// the call that owns it: a resume's, which question_answer draws no item
// for.
func (m *UI) viewedSessionStats() (turns, toolCalls int) {
	c := m.chat
	if entry, ok := m.viewedSessionEntry(); ok {
		c = entry.chat
	}
	for i := range c.Len() {
		item := c.ItemAt(i)
		if chat.IsAssistantHead(item) {
			turns++
		}
		if _, ok := item.(chat.ToolMessageItem); ok {
			toolCalls++
		}
	}
	return
}

// isViewedSubagentRunning reports whether the subagent session currently
// being viewed is still running. It determines running state from the
// parent agent item's ToolStatus rather than a time heuristic.
func (m *UI) isViewedSubagentRunning() bool {
	entry, ok := m.viewedSessionEntry()
	if !ok {
		return false
	}
	sid := entry.sessionID
	if m.com.Workspace.AgentSubagentRunning(sid) {
		return true
	}
	toolCallID, ok := m.agentItemToolCallID(sid)
	if !ok {
		return false
	}

	item := m.findParentMessageItem(toolCallID)
	tmi, ok := item.(chat.ToolMessageItem)
	if !ok {
		return false
	}
	return tmi.Status() == chat.ToolStatusRunning
}

// updateSidebarScrollState renders the sidebar content and computes scroll
// state (scrollability, max offset, clamp) before drawing. This keeps all
// state mutation in the update path rather than in the draw function.
func (m *UI) updateSidebarScrollState() {
	if m.session == nil || m.isCompact {
		return
	}

	const logoHeightBreakpoint = 30

	t := m.com.Styles
	width := m.layout.sidebar.Dx()
	height := m.layout.sidebar.Dy()

	contentWidth := max(width-2, 1)

	title := t.Sidebar.SessionTitle.Width(contentWidth).MaxHeight(2).Render(m.session.Title)
	cwd := common.PrettyPath(t, m.com.Workspace.WorkingDir(), contentWidth)
	sidebarLogo := m.sidebarLogo
	if height < logoHeightBreakpoint {
		sidebarLogo = lipgloss.JoinVertical(lipgloss.Left, logo.SmallRender(m.com.Styles, contentWidth, logo.Opts{
			RandomColor: true,
		}), "")
	}
	// The chips are a fixed row under the logo, outside the scrolling
	// content, so they're part of what's split off as the logo.
	if chips := sidebarChipsRow(m.features.headerChips(), contentWidth); chips != "" {
		sidebarLogo = lipgloss.JoinVertical(lipgloss.Left, sidebarLogo, chips, "")
	}

	var logoRect, contentRect image.Rectangle
	layout.Vertical(
		layout.Len(lipgloss.Height(sidebarLogo)),
		layout.Fill(1),
	).Split(m.layout.sidebar).Assign(&logoRect, &contentRect)

	contentHeight := contentRect.Dy()

	// Render all items without truncation; virtual scrolling handles overflow.
	jobsSection := m.jobsInfo(contentWidth, true, m.clock())
	lspSection := m.lspInfo(contentWidth, len(m.lspStates), true)
	mcpSection := m.mcpInfo(contentWidth, mcpCount(m.com.Config().MCP.Sorted(), m.mcpStates), true)
	skillsSection := m.skillsInfo(contentWidth, len(m.skillStatusItems()), true)

	// Build the scrollable content.
	sections := []string{
		title,
		"",
		cwd,
		"",
		m.modelInfo(contentWidth),
		"",
	}
	if jobsSection != "" {
		sections = append(sections, jobsSection, "")
	}
	sections = append(sections,
		lspSection,
		"",
		mcpSection,
		"",
		skillsSection,
	)
	content := lipgloss.JoinVertical(lipgloss.Left, sections...)

	totalLines := strings.Count(content, "\n") + 1
	m.sidebarContent = content
	m.sidebarTotalLines = totalLines
	m.sidebarContentWidth = contentWidth
	m.sidebarContentHeight = contentHeight
	m.sidebarDrawLogo = sidebarLogo
	m.sidebarScrollable = totalLines > contentHeight
	m.sidebarMaxOffsetVal = max(0, totalLines-contentHeight)

	// If the sidebar is focused but no longer scrollable (e.g. after a
	// resize), return focus to the chat.
	if m.focus == uiFocusSidebar && !m.sidebarScrollable {
		m.focus = uiFocusMain
		m.activeChat().Focus()
	}

	// Clamp sidebarOffset.
	if m.sidebarOffset > m.sidebarMaxOffsetVal {
		m.sidebarOffset = m.sidebarMaxOffsetVal
	}
}

// sidebarChipsRow is the header chips as one row of width, dropping
// unpinned chips from the last until they fit, or "" when there are none.
func sidebarChipsRow(chips []headerChip, width int) string {
	for len(chips) > 0 && !chips[len(chips)-1].pinned && lipgloss.Width(joinChips(chips)) > width {
		chips = chips[:len(chips)-1]
	}
	return ansi.Truncate(joinChips(chips), width, "…")
}

// drawSidebar renders the chat sidebar with a fixed logo and a
// virtual-scrolling content area with an auto-hiding scrollbar. While the
// sidebar is focused, the scrollbar stays visible.
func (m *UI) drawSidebar(scr uv.Screen, area uv.Rectangle) {
	if m.session == nil {
		return
	}

	sidebarLogo := m.sidebarDrawLogo
	contentWidth := m.sidebarContentWidth
	contentHeight := m.sidebarContentHeight
	totalLines := m.sidebarTotalLines

	var logoRect, contentRect image.Rectangle
	layout.Vertical(
		layout.Len(lipgloss.Height(sidebarLogo)),
		layout.Fill(1),
	).Split(area).Assign(&logoRect, &contentRect)

	// Slice visible lines.
	end := min(m.sidebarOffset+contentHeight, totalLines)
	lines := strings.Split(m.sidebarContent, "\n")
	visibleLines := lines[m.sidebarOffset:end]
	visibleStr := strings.Join(visibleLines, "\n")

	// Determine scrollbar visibility: always visible when focused, otherwise
	// auto-hide.
	scrollbarVisible := totalLines > contentHeight && (m.sidebarScrollbarVisible || m.focus == uiFocusSidebar)

	// Draw the fixed logo.
	uv.NewStyledString(
		lipgloss.NewStyle().
			MaxWidth(contentWidth).
			MaxHeight(lipgloss.Height(sidebarLogo)).
			Render(sidebarLogo),
	).Draw(scr, logoRect)

	// Draw the visible content in the scrollable area.
	uv.NewStyledString(
		lipgloss.NewStyle().
			MaxWidth(contentWidth).
			MaxHeight(contentHeight).
			Render(visibleStr),
	).Draw(scr, contentRect)

	// Draw scrollbar in the reserved column.
	if scrollbarVisible {
		scrollbar := common.Scrollbar(m.com.Styles, contentHeight, totalLines, contentHeight, m.sidebarOffset)
		if scrollbar != "" {
			scrollbarArea := image.Rectangle{
				Min: image.Point{X: area.Max.X - 1, Y: contentRect.Min.Y},
				Max: image.Point{X: area.Max.X, Y: area.Max.Y},
			}
			uv.NewStyledString(scrollbar).Draw(scr, scrollbarArea)
		}
	}
}

// mcpCount returns the number of MCP servers that have a state entry.
func mcpCount(mcpCfgs []config.MCP, states map[string]mcp.ClientInfo) int {
	count := 0
	for _, cfg := range mcpCfgs {
		if _, ok := states[cfg.Name]; ok {
			count++
		}
	}
	return count
}
