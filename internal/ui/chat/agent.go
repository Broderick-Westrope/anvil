package chat

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/anim"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/charmbracelet/x/ansi"
)

// -----------------------------------------------------------------------------
// Agent Tool
// -----------------------------------------------------------------------------

// NestedToolContainer is an interface for tool items that can contain nested tool calls.
type NestedToolContainer interface {
	NestedTools() []ToolMessageItem
	SetNestedTools(tools []ToolMessageItem)
	AddNestedTool(tool ToolMessageItem)
}

// DrillableAgent is implemented by tool items that own a child session and
// track live stats for collapsed display and drill-in navigation.
type DrillableAgent interface {
	SetChildSessionID(string)
	SetHasChildMessages(bool)
	IncrementTurns()
	IncrementToolCalls(n int)
	CountedToolIDs() map[string]bool
	SetTokens(int64)
	SetCost(float64)
	SetModel(string)
	SetStartedAt(time.Time)
	SetFinishedAt(time.Time)
	Stats() (turns int, toolCalls int)
}

var _ DrillableAgent = (*drillableAgentState)(nil)

// drillableAgentState holds the drill-in navigation fields and live stats
// shared by agent-like tool items. Methods call clearFunc to invalidate the
// render cache on state changes; set clearFunc to the owning item's
// clearCache method during construction.
type drillableAgentState struct {
	childSessionID   string
	hasChildMessages bool

	// Live stats updated via pubsub as child session messages arrive.
	turns          int
	toolCalls      int
	tokens         int64
	cost           float64
	model          string          // model observed on child assistant messages.
	countedToolIDs map[string]bool // track already-counted tool call IDs.

	// Timestamps for elapsed time display. startedAt is set once when the
	// first child message arrives; finishedAt is set when the tool call
	// finishes.
	startedAt  time.Time
	finishedAt time.Time

	clearFunc func() // set to baseToolMessageItem.clearCache during construction.
}

// AgentDrillIn returns the child session ID to drill into.
func (s *drillableAgentState) AgentDrillIn() string {
	return s.childSessionID
}

// SetChildSessionID sets the child session ID for drill-in navigation.
func (s *drillableAgentState) SetChildSessionID(id string) {
	s.childSessionID = id
}

// SetHasChildMessages sets whether the child session has received messages.
func (s *drillableAgentState) SetHasChildMessages(v bool) {
	if s.hasChildMessages == v {
		return
	}
	s.hasChildMessages = v
	s.clearFunc()
}

// Stats returns the current turn and tool call counts.
func (s *drillableAgentState) Stats() (turns, toolCalls int) {
	return s.turns, s.toolCalls
}

// IncrementTurns increments the turn count and clears the render cache.
func (s *drillableAgentState) IncrementTurns() {
	s.turns++
	s.clearFunc()
}

// IncrementToolCalls increments the tool call count and clears the render cache.
func (s *drillableAgentState) IncrementToolCalls(n int) {
	s.toolCalls += n
	s.clearFunc()
}

// SetTokens sets the token count and clears the render cache.
func (s *drillableAgentState) SetTokens(t int64) {
	s.tokens = t
	s.clearFunc()
}

// SetCost sets the cost and clears the render cache.
func (s *drillableAgentState) SetCost(c float64) {
	s.cost = c
	s.clearFunc()
}

// SetModel records the model observed on a child assistant message so the
// collapsed view can display it even when the task call had no explicit
// model override.
func (s *drillableAgentState) SetModel(m string) {
	if m == "" || s.model == m {
		return
	}
	s.model = m
	s.clearFunc()
}

// SetStartedAt records when the subagent began working. The first call wins,
// unless a later call provides an earlier timestamp from persisted session
// metadata.
func (s *drillableAgentState) SetStartedAt(t time.Time) {
	if t.IsZero() {
		return
	}
	if !s.startedAt.IsZero() && !t.Before(s.startedAt) {
		return
	}
	s.startedAt = t
	s.clearFunc()
}

// SetFinishedAt records when the subagent finished.
func (s *drillableAgentState) SetFinishedAt(t time.Time) {
	if t.IsZero() {
		return
	}
	s.finishedAt = t
	s.clearFunc()
}

// elapsed returns a formatted elapsed-time string for the stats line.
// Returns "" when the start time has not been set.
func (s *drillableAgentState) elapsed() string {
	if s.startedAt.IsZero() {
		return ""
	}
	var d time.Duration
	if s.finishedAt.IsZero() {
		d = time.Since(s.startedAt)
	} else {
		d = s.finishedAt.Sub(s.startedAt)
	}
	if d < 0 {
		d = 0
	}
	return common.FormatDuration(d)
}

// CountedToolIDs returns the map of already-counted tool call IDs, initialising
// it lazily.
func (s *drillableAgentState) CountedToolIDs() map[string]bool {
	if s.countedToolIDs == nil {
		s.countedToolIDs = make(map[string]bool)
	}
	return s.countedToolIDs
}

// AgentToolMessageItem is a message item that represents an agent tool call.
type AgentToolMessageItem struct {
	*baseToolMessageItem
	drillableAgentState

	nestedTools []ToolMessageItem

	// background is the child's own state when the call ran it in the
	// background, nil for a foreground call. A background call's tool
	// result arrives when the child starts, so the item follows the child
	// instead.
	background *backgroundChild
	// lead marks a task call the chief made, which starts or resumes a
	// lead.
	lead bool
	// targetState is a steered subagent's state as its drill-in shows it,
	// recorded when the drill-in opens.
	targetState string
}

// backgroundChild is what a background task call's item knows of its child.
type backgroundChild struct {
	running bool
	state   session.SubagentCallState
}

var (
	_ ToolMessageItem     = (*AgentToolMessageItem)(nil)
	_ NestedToolContainer = (*AgentToolMessageItem)(nil)
	_ AgentDrillInHandler = (*AgentToolMessageItem)(nil)
	_ KeyEventHandler     = (*AgentToolMessageItem)(nil)
)

// NewAgentToolMessageItem creates a new [AgentToolMessageItem].
func NewAgentToolMessageItem(
	sty *styles.Styles,
	toolCall message.ToolCall,
	result *message.ToolResult,
	canceled bool,
) *AgentToolMessageItem {
	t := &AgentToolMessageItem{}
	t.baseToolMessageItem = newBaseToolMessageItem(sty, toolCall, result, &AgentToolRenderContext{agent: t}, canceled)
	t.clearFunc = t.clearCache
	// Expose the observed child model to the copy path so copied text
	// matches the rendered header when no explicit override was passed.
	t.modelFunc = func() string { return t.model }
	// For the agent tool we keep spinning until the tool call is finished,
	// or for a background call until its child is. A steer draws no
	// animation: the background tick redraws its elapsed time.
	t.spinningFunc = func(state SpinningState) bool {
		return (!state.HasResult() || t.BackgroundRunning()) && !state.IsCanceled() && state.Status != ToolStatusWaitingForRestart &&
			t.steerKind() == notSteer
	}
	// Use a single-char shimmer animation for agent items, matching the
	// theme gradient used by other tool animations.
	t.anim = anim.New(anim.Settings{
		ID:          t.ID(),
		Size:        1,
		GradColorA:  sty.WorkingGradFromColor,
		GradColorB:  sty.WorkingGradToColor,
		CycleColors: true,
	})
	return t
}

// backgroundCall reports whether the item follows a background child: its
// call ran in the background and wasn't refused.
func (a *AgentToolMessageItem) backgroundCall() bool {
	return a.background != nil && (a.result == nil || !a.result.IsError)
}

// SetBackgroundChild marks the item as a background task call and records
// its child's state: running, or how it ended and when. An empty state
// says the call has no background child, so the item drops the marker and
// renders from its tool result.
func (a *AgentToolMessageItem) SetBackgroundChild(running bool, state session.SubagentCallState, finishedAt time.Time) {
	a.background = &backgroundChild{running: running, state: state}
	if state == "" {
		a.background = nil
	}
	a.finishedAt = time.Time{}
	if !running {
		a.finishedAt = finishedAt
	}
	a.clearCache()
	a.Bump()
}

// BackgroundRunning reports whether the item is a background task call
// whose child is still running.
func (a *AgentToolMessageItem) BackgroundRunning() bool {
	return a.backgroundCall() && a.background.running
}

// SetFinishedAt records when the subagent finished. A background call's
// finish comes from SetBackgroundChild, not from its tool result.
func (a *AgentToolMessageItem) SetFinishedAt(t time.Time) {
	if a.backgroundCall() {
		return
	}
	a.drillableAgentState.SetFinishedAt(t)
}

// backgroundEnd returns the header status and stats-line word for a
// background call whose child has ended; ok is false for a foreground call.
func (a *AgentToolMessageItem) backgroundEnd() (status ToolStatus, word string, ok bool) {
	if !a.backgroundCall() {
		return 0, "", false
	}
	state := a.background.state
	if state == session.SubagentCallRunning {
		// Recorded as running by a process that isn't running it here.
		return ToolStatusRunning, "", true
	}
	status, ok = subagentEndStatus[state]
	if ok && status != ToolStatusSuccess {
		word = string(state)
	}
	return status, word, ok
}

// Advance implements [Animatable].
//
// Advances the item's own spinner and every spinning nested tool in one
// frame, bumping the parent's F6 list-cache version. Nested tools are not
// list entries of their own: their renders are embedded inline in this
// parent's output, so the list only checks the parent's version. Without
// the bump the list cache would serve the previously rendered frame
// indefinitely and the spinner would appear frozen.
func (a *AgentToolMessageItem) Advance() bool {
	if !a.Spinning() {
		return false
	}
	a.anim.Advance()
	advanceNested(a.nestedTools)
	a.Bump()
	return true
}

// advanceNested advances every spinning nested tool by one frame.
func advanceNested(tools []ToolMessageItem) {
	for _, nested := range tools {
		if s, ok := nested.(Animatable); ok && s.Spinning() {
			s.Advance()
		}
	}
}

// NestedTools returns the nested tools.
func (a *AgentToolMessageItem) NestedTools() []ToolMessageItem {
	return a.nestedTools
}

// SetNestedTools sets the nested tools.
//
// SetNestedTools always bumps the version. The previous design
// deduped when the slice's length and element pointers were
// unchanged, but the live update path in internal/ui/model/ui.go
// mutates existing children in place (SetToolCall / SetResult on the
// same pointers) and then calls SetNestedTools with the same slice.
// Pointer-equality dedupe in that case skips the parent Bump even
// though the parent's rendered output (which embeds the children
// inline) has changed, leaving a stale parent entry in the list
// cache. Always bumping is cheap (one uint64 increment) and called
// at most once per agent event; in the rare case the slice is
// truly unchanged the worst case is one extra parent re-render
// while every child cache hit stays warm.
func (a *AgentToolMessageItem) SetNestedTools(tools []ToolMessageItem) {
	a.nestedTools = tools
	a.clearCache()
	a.Bump()
}

// AddNestedTool adds a nested tool.
func (a *AgentToolMessageItem) AddNestedTool(tool ToolMessageItem) {
	// Mark nested tools as simple (compact) rendering.
	if s, ok := tool.(Compactable); ok {
		s.SetCompact(true)
	}
	a.nestedTools = append(a.nestedTools, tool)
	a.clearCache()
	a.Bump()
}

// AgentDrillInLabel returns the breadcrumb label for this item.
func (a *AgentToolMessageItem) AgentDrillInLabel() string {
	params := a.taskParams()
	if a.lead {
		return leadTitle(params)
	}
	return agentBreadcrumbLabel(taskAgentType(params), params.Description)
}

// leadTitle is a lead's phrase title as its task call names it: the
// description, or the handle a resume without one names.
func leadTitle(params agent.TaskParams) string {
	return cmp.Or(oneLineSpace.Replace(params.Description), params.Resume)
}

// leadDisplayName is a chief task call's header: "Lead", the model, the
// title and the /command the lead started on. A resume's handle names no
// agent type.
func leadDisplayName(input string, params agent.TaskParams, model string) string {
	return agentDisplayName("lead", leadTitle(params), model) + leadCommand(input)
}

// leadCommand is " /<command>" for a chief task call that names a
// command, else "".
func leadCommand(input string) string {
	var started struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal([]byte(input), &started)
	if started.Command == "" {
		return ""
	}
	return " /" + started.Command
}

// AgentDrillIn returns the child session ID to drill into. A steer opens
// its tool drill-in instead, which links to the session.
func (a *AgentToolMessageItem) AgentDrillIn() string {
	if a.steerKind() != notSteer {
		return ""
	}
	return a.childSessionID
}

// ToolDrillIn shadows baseToolMessageItem: agents use session drill-in,
// and only a steer that was sent has a tool drill-in.
func (a *AgentToolMessageItem) ToolDrillIn() ToolMessageItem {
	if a.steerOpens() {
		return a
	}
	return nil
}

// ToolDrillInLabel shadows baseToolMessageItem: a steer's title, else "".
func (a *AgentToolMessageItem) ToolDrillInLabel() string {
	if a.steerKind() != notSteer {
		return a.steerTitle()
	}
	return ""
}

// HandleKeyEvent implements [KeyEventHandler]. It handles the →/l keys for
// drill-in navigation: a steer's tool drill-in, or the child session when
// one is available. It delegates other keys to the base handler.
func (a *AgentToolMessageItem) HandleKeyEvent(key tea.KeyMsg) (bool, tea.Cmd) {
	k := key.String()
	if (k == "right" || k == "l") && a.steerKind() != notSteer {
		// A steer being sent has no drill-in yet, and isn't the generic
		// tool detail either.
		if !a.steerOpens() {
			return true, nil
		}
		return true, a.steerDrillIn()
	}
	if (k == "right" || k == "l") && a.childSessionID != "" {
		return true, func() tea.Msg {
			return util.AgentDrillInMsg{
				SessionID: a.childSessionID,
				Label:     a.AgentDrillInLabel(),
			}
		}
	}
	return a.baseToolMessageItem.HandleKeyEvent(key)
}

// AgentToolRenderContext renders agent tool messages.
type AgentToolRenderContext struct {
	agent *AgentToolMessageItem
}

// RenderTool implements the [ToolRenderer] interface.
func (r *AgentToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	if kind := r.agent.steerKind(); kind != notSteer {
		return r.agent.renderSteer(sty, kind, width, opts)
	}
	var params agent.TaskParams
	_ = json.Unmarshal([]byte(opts.ToolCall.Input), &params)

	// Prefer the explicit override from the task call; fall back to the
	// model observed on child session messages so the model is always
	// shown. The fallback stays empty until the first child assistant
	// message arrives, so no model is shown while the agent is spawning.
	model := params.Model
	if model == "" {
		model = r.agent.model
	}

	displayName := agentDisplayName(taskAgentType(params), params.Description, model)
	if r.agent.lead {
		displayName = leadDisplayName(opts.ToolCall.Input, params, model)
	}

	// Line 1: status icon + display name.
	// While the tool is running, override the icon to reflect the two running
	// sub-states:
	//   Spawned  (!hasChildMessages) — static ⋯ icon in the pending colour.
	//   Working  (hasChildMessages)  — single-char animated shimmer.
	// Once the tool finishes, fall back to the standard ✓/× icon via toolHeader.
	// A background call follows its child rather than its tool result.
	var header string
	endStatus, endWord, background := r.agent.backgroundEnd()
	if (!opts.HasResult() || r.agent.BackgroundRunning()) && !opts.IsCanceled() && opts.Status != ToolStatusWaitingForRestart {
		var icon string
		if r.agent.hasChildMessages {
			// Working state: single-char animated shimmer.
			icon = opts.Anim.Render()
		} else {
			// Spawned state: static ellipsis in the pending colour.
			icon = sty.Tool.IconPending.Render(styles.SpinnerIcon)
		}
		header = toolHeaderWithIcon(sty, icon, displayName, width, opts)
	} else {
		status := opts.Status
		if background && !opts.IsCanceled() {
			status = endStatus
		}
		header = toolHeader(sty, status, displayName, width, opts)
	}

	if opts.Compact {
		return header
	}

	// Line 2: live stats (turns, tools, tokens, cost, elapsed).
	statsLine := formatStatsLine(sty, r.agent.turns, r.agent.toolCalls, r.agent.tokens, r.agent.cost, r.agent.elapsed(), width)
	if endWord != "" && !r.agent.BackgroundRunning() {
		statsLine += sty.Tool.StatsSep.Render(" · ") + sty.Tool.StatsLine.Render(endWord)
	}

	return lipgloss.JoinVertical(lipgloss.Left, header, statsLine)
}

// agentDisplayName returns a human-readable name for a task tool call.
// It capitalises the subagent type (e.g. "explorer" → "Explorer") and
// appends a dash-separated description when available (e.g.
// "Explorer — Search auth middleware"). Falls back to the description
// alone or "Unknown Agent" when the type is empty. When model is
// non-empty, a short model identifier is appended in parentheses
// (e.g. "Reviewer (opus-4-6)").
func agentDisplayName(subagentType, description, model string) string {
	var name string
	if subagentType != "" {
		// Capitalise each word and replace hyphens with spaces
		// (e.g. "devils-advocate" → "Devils Advocate").
		parts := strings.Split(subagentType, "-")
		for i, p := range parts {
			if len(p) > 0 {
				parts[i] = strings.ToUpper(p[:1]) + p[1:]
			}
		}
		name = strings.Join(parts, " ")
	} else {
		name = "Unknown Agent"
	}

	// Append a short model identifier to the agent name so the user
	// sees who is running (e.g. "Reviewer (opus-4-6)").
	if model != "" {
		shortModel := model
		if idx := strings.LastIndex(model, "/"); idx >= 0 {
			shortModel = model[idx+1:]
		}
		// Strip common "claude-" prefix for brevity.
		shortModel = strings.TrimPrefix(shortModel, "claude-")
		name = name + " (" + shortModel + ")"
	}

	// Append the task description after the identity so the user sees
	// what the agent is doing (e.g. "Explorer (opus-4-6) — Search auth").
	if description != "" {
		name = name + " — " + description
	}

	return name
}

// agentBreadcrumbLabel builds a breadcrumb label like "Explorer: Search auth".
// It capitalises the subagent type and appends the description. Falls back to
// "Agent" when the type is empty.
func agentBreadcrumbLabel(subagentType, description string) string {
	var name string
	if subagentType != "" {
		parts := strings.Split(subagentType, "-")
		for i, p := range parts {
			if len(p) > 0 {
				parts[i] = strings.ToUpper(p[:1]) + p[1:]
			}
		}
		name = strings.Join(parts, " ")
	} else {
		name = "Agent"
	}
	if description != "" {
		name += ": " + oneLineSpace.Replace(description)
	}
	return name
}

// formatStatsLine formats the stats line for a collapsed agent tool view.
// The format is: "  3 turns · 12 tools · 4.2k tokens · $0.02 · 14s"
// For narrow widths (<80), it abbreviates: "  3t · 12tl · 4.2k · $0.02 · 14s".
func formatStatsLine(sty *styles.Styles, turns, toolCalls int, tokens int64, cost float64, elapsed string, width int) string {
	sep := sty.Tool.StatsSep.Render(" · ")
	narrow := width < 80

	var parts []string
	if narrow {
		parts = append(parts, sty.Tool.StatsLine.Render(fmt.Sprintf("%dt", turns)))
		parts = append(parts, sty.Tool.StatsLine.Render(fmt.Sprintf("%dtl", toolCalls)))
	} else {
		parts = append(parts, sty.Tool.StatsLine.Render(fmt.Sprintf("%d turns", turns)))
		parts = append(parts, sty.Tool.StatsLine.Render(fmt.Sprintf("%d tools", toolCalls)))
	}

	if tokenStr := formatAgentTokens(tokens, narrow); tokenStr != "" {
		parts = append(parts, sty.Tool.StatsLine.Render(tokenStr))
	}

	if cost > 0 {
		parts = append(parts, sty.Tool.StatsLine.Render(fmt.Sprintf("$%.2f", cost)))
	}

	if elapsed != "" {
		parts = append(parts, sty.Tool.StatsLine.Render(elapsed))
	}

	return "  " + strings.Join(parts, sep)
}

// formatAgentTokens formats a token count with k/M suffixes. Returns an empty
// string for zero. For abbreviated mode (narrow terminal), the "tokens" label
// is omitted.
func formatAgentTokens(tokens int64, abbreviated bool) string {
	if tokens == 0 {
		return ""
	}
	var num string
	switch {
	case tokens >= 1_000_000:
		num = fmt.Sprintf("%.1fM", float64(tokens)/1_000_000)
	case tokens >= 1000:
		num = fmt.Sprintf("%.1fk", float64(tokens)/1000)
	default:
		num = fmt.Sprintf("%d", tokens)
	}
	if abbreviated {
		return num
	}
	return num + " tokens"
}

// -----------------------------------------------------------------------------
// Agentic Fetch Tool
// -----------------------------------------------------------------------------

// AgenticFetchToolMessageItem is a message item that represents an agentic fetch tool call.
type AgenticFetchToolMessageItem struct {
	*baseToolMessageItem
	drillableAgentState

	nestedTools []ToolMessageItem
}

var (
	_ ToolMessageItem     = (*AgenticFetchToolMessageItem)(nil)
	_ NestedToolContainer = (*AgenticFetchToolMessageItem)(nil)
	_ AgentDrillInHandler = (*AgenticFetchToolMessageItem)(nil)
	_ KeyEventHandler     = (*AgenticFetchToolMessageItem)(nil)
)

// NewAgenticFetchToolMessageItem creates a new [AgenticFetchToolMessageItem].
func NewAgenticFetchToolMessageItem(
	sty *styles.Styles,
	toolCall message.ToolCall,
	result *message.ToolResult,
	canceled bool,
) *AgenticFetchToolMessageItem {
	t := &AgenticFetchToolMessageItem{}
	t.baseToolMessageItem = newBaseToolMessageItem(sty, toolCall, result, &AgenticFetchToolRenderContext{fetch: t}, canceled)
	// The embedded drillableAgentState.model field is populated by generic
	// DrillableAgent callers but intentionally not displayed: agentic fetch
	// renders a fixed "Agentic Fetch" title without a model identifier.
	t.clearFunc = t.clearCache
	// For the agentic fetch tool we keep spinning until the tool call is finished.
	t.spinningFunc = func(state SpinningState) bool {
		return !state.HasResult() && !state.IsCanceled()
	}
	// Use a single-char shimmer animation for agent items, matching the
	// theme gradient used by other tool animations.
	t.anim = anim.New(anim.Settings{
		ID:          t.ID(),
		Size:        1,
		GradColorA:  sty.WorkingGradFromColor,
		GradColorB:  sty.WorkingGradToColor,
		CycleColors: true,
	})
	return t
}

// Advance implements [Animatable]. See [AgentToolMessageItem.Advance] for
// the parent-bump rationale; without this override the embedded base
// Advance would never advance the nested tools.
func (a *AgenticFetchToolMessageItem) Advance() bool {
	if a.result != nil || a.Status() == ToolStatusCanceled {
		return false
	}
	a.anim.Advance()
	advanceNested(a.nestedTools)
	a.Bump()
	return true
}

// NestedTools returns the nested tools.
func (a *AgenticFetchToolMessageItem) NestedTools() []ToolMessageItem {
	return a.nestedTools
}

// SetNestedTools sets the nested tools. Always bumps the version;
// see [AgentToolMessageItem.SetNestedTools] for the rationale.
func (a *AgenticFetchToolMessageItem) SetNestedTools(tools []ToolMessageItem) {
	a.nestedTools = tools
	a.clearCache()
	a.Bump()
}

// AddNestedTool adds a nested tool.
func (a *AgenticFetchToolMessageItem) AddNestedTool(tool ToolMessageItem) {
	// Mark nested tools as simple (compact) rendering.
	if s, ok := tool.(Compactable); ok {
		s.SetCompact(true)
	}
	a.nestedTools = append(a.nestedTools, tool)
	a.clearCache()
	a.Bump()
}

// AgentDrillInLabel returns the breadcrumb label for this item.
func (a *AgenticFetchToolMessageItem) AgentDrillInLabel() string {
	var params agenticFetchParams
	_ = json.Unmarshal([]byte(a.toolCall.Input), &params)
	prompt := ansi.Truncate(oneLineSpace.Replace(params.Prompt), 40, "…")
	return "Fetch: " + prompt
}

// ToolDrillIn shadows baseToolMessageItem — agentic fetch uses session
// drill-in, not tool drill-in.
func (a *AgenticFetchToolMessageItem) ToolDrillIn() ToolMessageItem { return nil }

// ToolDrillInLabel shadows baseToolMessageItem — agentic fetch uses session
// drill-in.
func (a *AgenticFetchToolMessageItem) ToolDrillInLabel() string { return "" }

// HandleKeyEvent implements [KeyEventHandler]. It handles the →/l keys for
// drill-in navigation when a child session is available, and delegates other
// keys to the base handler.
func (a *AgenticFetchToolMessageItem) HandleKeyEvent(key tea.KeyMsg) (bool, tea.Cmd) {
	if k := key.String(); (k == "right" || k == "l") && a.childSessionID != "" {
		return true, func() tea.Msg {
			return util.AgentDrillInMsg{
				SessionID: a.childSessionID,
				Label:     a.AgentDrillInLabel(),
			}
		}
	}
	return a.baseToolMessageItem.HandleKeyEvent(key)
}

// AgenticFetchToolRenderContext renders agentic fetch tool messages.
type AgenticFetchToolRenderContext struct {
	fetch *AgenticFetchToolMessageItem
}

// agenticFetchParams matches tools.AgenticFetchParams.
type agenticFetchParams struct {
	URL    string `json:"url,omitempty"`
	Prompt string `json:"prompt"`
}

// RenderTool implements the [ToolRenderer] interface.
func (r *AgenticFetchToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	var params agenticFetchParams
	_ = json.Unmarshal([]byte(opts.ToolCall.Input), &params)

	// Build header with optional URL param.
	var toolParams []string
	if params.URL != "" {
		toolParams = append(toolParams, params.URL)
	}

	// Line 1: status icon + display name with optional URL.
	// While the tool is running, override the icon to reflect the two running
	// sub-states:
	//   Spawned  (!hasChildMessages) — static ⋯ icon in the pending colour.
	//   Working  (hasChildMessages)  — single-char animated shimmer.
	// Once the tool finishes, fall back to the standard ✓/× icon via toolHeader.
	var header string
	if !opts.HasResult() && !opts.IsCanceled() {
		var icon string
		if r.fetch.hasChildMessages {
			// Working state: single-char animated shimmer.
			icon = opts.Anim.Render()
		} else {
			// Spawned state: static ellipsis in the pending colour.
			icon = sty.Tool.IconPending.Render(styles.SpinnerIcon)
		}
		header = toolHeaderWithIcon(sty, icon, "Agentic Fetch", width, opts, toolParams...)
	} else {
		header = toolHeader(sty, opts.Status, "Agentic Fetch", width, opts, toolParams...)
	}

	if opts.Compact {
		return header
	}

	// Line 2: live stats (turns, tools, tokens, cost, elapsed).
	statsLine := formatStatsLine(sty, r.fetch.turns, r.fetch.toolCalls, r.fetch.tokens, r.fetch.cost, r.fetch.elapsed(), width)

	return lipgloss.JoinVertical(lipgloss.Left, header, statsLine)
}

// taskAgentType returns the agent type a task call runs. A resume usually
// omits subagent_type, so the type comes from its handle,
// "<type>-<suffix>".
func taskAgentType(params agent.TaskParams) string {
	if params.SubagentType != "" || params.Resume == "" {
		return params.SubagentType
	}
	// A handle without a dash gives no type.
	return params.Resume[:max(strings.LastIndexByte(params.Resume, '-'), 0)]
}
