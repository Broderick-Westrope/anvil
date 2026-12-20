package chat

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/tree"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/diff"
	"github.com/Broderick-Westrope/anvil/internal/fsext"
	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/stringext"
	"github.com/Broderick-Westrope/anvil/internal/ui/anim"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/charmbracelet/x/ansi"
)

// assistantMessageTruncateFormat is the hint shown for truncated tool
// output. The name predates the thinking drill-in, when assistant thinking
// used it too.
const assistantMessageTruncateFormat = "… (%d lines hidden) [click or space to expand]"

// responseContextHeight limits the number of lines displayed in tool output.
const responseContextHeight = 10

// toolBodyLeftPaddingTotal represents the padding that should be applied to each tool body.
const toolBodyLeftPaddingTotal = 2

// collapsedMaxLines returns the number of lines to display when content
// is collapsed. If collapsing would hide only a single line, all lines
// are shown instead.
func collapsedMaxLines(totalLines int) int {
	if totalLines <= responseContextHeight+1 {
		return totalLines
	}
	return responseContextHeight
}

// ToolStatus represents the current state of a tool call.
type ToolStatus int

const (
	ToolStatusAwaitingPermission ToolStatus = iota
	ToolStatusRunning
	ToolStatusSuccess
	ToolStatusError
	ToolStatusCanceled
	ToolStatusWaitingForRestart
)

// ToolMessageItem represents a tool call message in the chat UI.
type ToolMessageItem interface {
	MessageItem

	ToolCall() message.ToolCall
	SetToolCall(tc message.ToolCall)
	SetResult(res *message.ToolResult)
	MessageID() string
	SetMessageID(id string)
	SetStatus(status ToolStatus)
	Status() ToolStatus
	HasResult() bool
	// SetStepRunning records whether the step that made the call is still
	// in flight. A call without a result only shows a live duration while
	// its step runs; otherwise it was orphaned, such as by a crash.
	SetStepRunning(running bool)
	// TimerCandidate reports whether the call is running with a known
	// start, so it needs refreshing each tick while its step is in flight
	// (it shows a duration once it reaches the threshold).
	TimerCandidate() bool
}

// Compactable is an interface for tool items that can render in a compacted mode.
// When compact mode is enabled, tools render as a compact single-line header.
type Compactable interface {
	SetCompact(compact bool)
}

// SpinningState contains the state passed to SpinningFunc for custom spinning logic.
type SpinningState struct {
	ToolCall message.ToolCall
	Result   *message.ToolResult
	Status   ToolStatus
}

// IsCanceled returns true if the tool status is canceled.
func (s *SpinningState) IsCanceled() bool {
	return s.Status == ToolStatusCanceled
}

// HasResult returns true if the result is not nil.
func (s *SpinningState) HasResult() bool {
	return s.Result != nil
}

// SpinningFunc is a function type for custom spinning logic.
// Returns true if the tool should show the spinning animation.
type SpinningFunc func(state SpinningState) bool

// DefaultToolRenderContext implements the default [ToolRenderer] interface.
type DefaultToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (d *DefaultToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	return "TODO: Implement Tool Renderer For: " + opts.ToolCall.Name
}

// ToolRenderOpts contains the data needed to render a tool call.
type ToolRenderOpts struct {
	ToolCall        message.ToolCall
	Result          *message.ToolResult
	Anim            *anim.Anim
	ExpandedContent bool
	Compact         bool
	IsSpinning      bool
	Status          ToolStatus
	NoTruncate      bool
	// OneLineHeader keeps the header on one line when the content is
	// expanded, for a caller that drops the header's line. toolParamList
	// enforces it, so a header built without that has to hold itself to
	// one line. The item also leaves its hook lines out, since they'd sit
	// above the header; the caller draws them.
	OneLineHeader bool
	// MessageCreatedAt is when the assistant message carrying the tool call
	// was created, in whole seconds; zero when unknown.
	MessageCreatedAt time.Time
	// Now is the render time, used for live elapsed counters.
	Now time.Time
	// Duration is how long the call ran, shown at the end of its header;
	// zero shows nothing.
	Duration time.Duration
}

// IsPending returns true if the tool call is still pending (not finished and
// not canceled).
func (o *ToolRenderOpts) IsPending() bool {
	return !o.ToolCall.Finished && !o.IsCanceled()
}

// IsCanceled returns true if the tool status is canceled.
func (o *ToolRenderOpts) IsCanceled() bool {
	return o.Status == ToolStatusCanceled
}

// HasResult returns true if the result is not nil.
func (o *ToolRenderOpts) HasResult() bool {
	return o.Result != nil
}

// HasEmptyResult returns true if the result is nil or has empty content.
func (o *ToolRenderOpts) HasEmptyResult() bool {
	return o.Result == nil || o.Result.Content == ""
}

// ToolRenderer represents an interface for rendering tool calls.
type ToolRenderer interface {
	RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string
}

// ToolRendererFunc is a function type that implements the [ToolRenderer] interface.
type ToolRendererFunc func(sty *styles.Styles, width int, opts *ToolRenderOpts) string

// RenderTool implements the ToolRenderer interface.
func (f ToolRendererFunc) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	return f(sty, width, opts)
}

// baseToolMessageItem represents a tool call message that can be displayed in the UI.
type baseToolMessageItem struct {
	*list.Versioned
	*highlightableMessageItem
	*cachedMessageItem
	*focusableMessageItem

	toolRenderer ToolRenderer
	toolCall     message.ToolCall
	result       *message.ToolResult
	messageID    string
	status       ToolStatus
	// we use this so we can efficiently cache
	// tools that have a capped width (e.x bash.. and others)
	hasCappedWidth bool
	// isCompact indicates this tool should render in compact mode.
	isCompact bool
	// expandPatterns are the expanded_tools patterns, kept for a
	// call_mcp_tool item: its inner name, which they match, is only known
	// once its input has streamed in.
	expandPatterns []string
	// spinningFunc allows tools to override the default spinning logic.
	// If nil, uses the default: !toolCall.Finished && !canceled.
	spinningFunc SpinningFunc
	// modelFunc optionally returns the resolved model for agent-like tools.
	// Used by formatParametersForCopy as a fallback when the tool input has
	// no explicit model override, keeping copied text consistent with the
	// rendered header.
	modelFunc func() string

	sty             *styles.Styles
	anim            *anim.Anim
	expandedContent bool
	noTruncate      bool
	oneLineHeader   bool
	resultVersion   uint64
	// messageCreatedAt is when the assistant message carrying the tool
	// call was created.
	messageCreatedAt time.Time
	// stepRunning reports whether the step that made the call is still
	// in flight.
	stepRunning bool
	*toolFile
}

var _ Expandable = (*baseToolMessageItem)(nil)

// newBaseToolMessageItem is the internal constructor for base tool message items.
func newBaseToolMessageItem(
	sty *styles.Styles,
	toolCall message.ToolCall,
	result *message.ToolResult,
	toolRenderer ToolRenderer,
	canceled bool,
) *baseToolMessageItem {
	var hasCappedWidth bool
	switch toolCall.Name {
	case tools.JobKillToolName, tools.JobListToolName, tools.DownloadToolName, tools.LSPRestartToolName,
		tools.TodosToolName, tools.FetchToolName, tools.WebFetchToolName,
		tools.WebSearchToolName, tools.AgenticFetchToolName, agent.TaskToolName:
		hasCappedWidth = true
	}

	status := ToolStatusRunning
	if canceled {
		status = ToolStatusCanceled
	}

	v := list.NewVersioned()
	t := &baseToolMessageItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		cachedMessageItem:        &cachedMessageItem{},
		focusableMessageItem:     newFocusableMessageItem(v),
		sty:                      sty,
		toolRenderer:             toolRenderer,
		toolCall:                 toolCall,
		result:                   result,
		status:                   status,
		hasCappedWidth:           hasCappedWidth,
	}
	t.anim = anim.New(anim.Settings{
		ID:          toolCall.ID,
		Size:        15,
		GradColorA:  sty.WorkingGradFromColor,
		GradColorB:  sty.WorkingGradToColor,
		LabelColor:  sty.WorkingLabelColor,
		CycleColors: true,
	})
	t.toolFile = &toolFile{source: t}

	return t
}

// ToolItemOptions configures how tool message items render.
type ToolItemOptions struct {
	// ExpandedPatterns lists the tools that render expanded by default.
	ExpandedPatterns []string
	// WorkingDir is the project directory. Bash commands that only cd into
	// it before running have that prefix hidden.
	WorkingDir string
	// ChiefSessionID is the chief window's session, or "". Every task call
	// it makes starts or resumes a lead.
	ChiefSessionID string
	// leads is set by ForSession when the items are the chief's own.
	leads bool
}

// ForSession is opts for the items of a message in sessionID.
func (o ToolItemOptions) ForSession(sessionID string) ToolItemOptions {
	o.leads = o.ChiefSessionID != "" && sessionID == o.ChiefSessionID
	return o
}

// NewToolMessageItem creates a new [ToolMessageItem] based on the tool call name.
//
// It returns a specific tool message item type if implemented, otherwise it
// returns a generic tool message item. The messageID is the ID of the assistant
// message containing this tool call.
func NewToolMessageItem(
	sty *styles.Styles,
	messageID string,
	toolCall message.ToolCall,
	result *message.ToolResult,
	canceled bool,
	opts ToolItemOptions,
) ToolMessageItem {
	var item ToolMessageItem
	switch toolCall.Name {
	case tools.BashToolName:
		item = NewBashToolMessageItem(sty, toolCall, result, canceled, opts.WorkingDir)
	case tools.JobOutputToolName:
		item = NewJobOutputToolMessageItem(sty, toolCall, result, canceled)
	case tools.JobKillToolName:
		item = NewJobKillToolMessageItem(sty, toolCall, result, canceled)
	case tools.ViewToolName:
		item = NewViewToolMessageItem(sty, toolCall, result, canceled)
	case tools.WriteToolName:
		item = NewWriteToolMessageItem(sty, toolCall, result, canceled)
	case tools.EditToolName:
		item = NewEditToolMessageItem(sty, toolCall, result, canceled)
	case tools.MultiEditToolName:
		item = NewMultiEditToolMessageItem(sty, toolCall, result, canceled)
	case tools.GlobToolName:
		item = NewGlobToolMessageItem(sty, toolCall, result, canceled)
	case tools.GrepToolName:
		item = NewGrepToolMessageItem(sty, toolCall, result, canceled)
	case tools.LSToolName:
		item = NewLSToolMessageItem(sty, toolCall, result, canceled)
	case tools.DownloadToolName:
		item = NewDownloadToolMessageItem(sty, toolCall, result, canceled)
	case tools.FetchToolName:
		item = NewFetchToolMessageItem(sty, toolCall, result, canceled)
	case tools.SourcegraphToolName:
		item = NewSourcegraphToolMessageItem(sty, toolCall, result, canceled)
	case tools.DiagnosticsToolName:
		item = NewDiagnosticsToolMessageItem(sty, toolCall, result, canceled)
	case agent.TaskToolName:
		agentItem := NewAgentToolMessageItem(sty, toolCall, result, canceled)
		agentItem.lead = opts.leads
		item = agentItem
	case tools.AgenticFetchToolName:
		item = NewAgenticFetchToolMessageItem(sty, toolCall, result, canceled)
	case tools.WebFetchToolName:
		item = NewWebFetchToolMessageItem(sty, toolCall, result, canceled)
	case tools.WebSearchToolName:
		item = NewWebSearchToolMessageItem(sty, toolCall, result, canceled)
	case tools.TodosToolName:
		item = NewTodosToolMessageItem(sty, toolCall, result, canceled)
	case tools.ReferencesToolName:
		item = NewReferencesToolMessageItem(sty, toolCall, result, canceled)
	case tools.LSPRestartToolName:
		item = NewLSPRestartToolMessageItem(sty, toolCall, result, canceled)
	case tools.CallMCPToolToolName:
		item = NewCatalogueCallMessageItem(sty, toolCall, result, canceled, opts.ExpandedPatterns)
	default:
		if IsDockerMCPTool(toolCall.Name) {
			item = NewDockerMCPToolMessageItem(sty, toolCall, result, canceled)
		} else if strings.HasPrefix(toolCall.Name, "mcp_") {
			item = NewMCPToolMessageItem(sty, toolCall, result, canceled)
		} else {
			item = NewGenericToolMessageItem(sty, toolCall, result, canceled)
		}
	}
	// Default most tools to compact rendering. Todos and agent-like tools
	// are excluded because they manage their own display.
	switch toolCall.Name {
	case tools.TodosToolName, agent.TaskToolName, tools.AgenticFetchToolName:
		// Keep current (expanded) behavior.
	default:
		compact := !config.IsToolExpanded(opts.ExpandedPatterns, expandName(toolCall))
		if compactable, ok := item.(Compactable); ok {
			compactable.SetCompact(compact)
		}
	}

	item.SetMessageID(messageID)
	return item
}

// SetCompact implements the Compactable interface.
func (t *baseToolMessageItem) SetCompact(compact bool) {
	if t.isCompact == compact {
		return
	}
	t.isCompact = compact
	t.clearCache()
	t.Bump()
}

// contentWidth is the width the tool lays its content out at in a list of
// width.
func (t *baseToolMessageItem) contentWidth(width int) int {
	if t.hasCappedWidth {
		return cappedMessageWidth(width)
	}
	return width - MessageLeftPaddingTotal
}

// currentRenderState implements detailRenderConfigurable.
func (t *baseToolMessageItem) currentRenderState() renderState {
	return renderState{
		compact:       t.isCompact,
		expanded:      t.expandedContent,
		noTruncate:    t.noTruncate,
		oneLineHeader: t.oneLineHeader,
	}
}

// setRenderState implements detailRenderConfigurable.
func (t *baseToolMessageItem) setRenderState(s renderState) {
	t.isCompact = s.compact
	t.expandedContent = s.expanded
	t.noTruncate = s.noTruncate
	t.oneLineHeader = s.oneLineHeader
	t.clearCache()
}

// IsCompact reports whether this tool is currently in compact rendering mode.
func (t *baseToolMessageItem) IsCompact() bool {
	return t.isCompact
}

// ResultVersion returns a counter that increments each time the result is set.
// Used for cache invalidation in tool detail items.
func (t *baseToolMessageItem) ResultVersion() uint64 {
	return t.resultVersion
}

// Result is the tool's result, or nil before it has one.
func (t *baseToolMessageItem) Result() *message.ToolResult {
	return t.result
}

// ID returns the unique identifier for this tool message item.
func (t *baseToolMessageItem) ID() string {
	return t.toolCall.ID
}

// Spinning implements [Animatable].
func (t *baseToolMessageItem) Spinning() bool {
	return t.isSpinning()
}

// Advance implements [Animatable].
//
// Bumps the F6 list-cache version so the next draw re-renders this
// item: a spinner frame mutates anim's internal counter, which changes
// the rendered output but is invisible to the per-item caches. Without
// the bump the list cache would serve the previously rendered frame
// indefinitely and the spinner would appear frozen.
func (t *baseToolMessageItem) Advance() bool {
	if !t.isSpinning() {
		return false
	}
	t.anim.Advance()
	t.Bump()
	return true
}

// RawRender implements [MessageItem].
func (t *baseToolMessageItem) RawRender(width int) string {
	content, height, toolItemWidth := t.renderContent(width)
	return t.renderHighlighted(content, toolItemWidth, height)
}

// renderContent renders the tool, unhighlighted, for a list of width,
// from the cache unless it is spinning. It returns the content, its
// height, and the width it was laid out at.
func (t *baseToolMessageItem) renderContent(width int) (string, int, int) {
	toolItemWidth := t.contentWidth(width)

	content, height, ok := t.getCachedRender(toolItemWidth)
	// if we are spinning or there is no cache rerender
	if !ok || t.isSpinning() {
		now := time.Now()
		content = t.toolRenderer.RenderTool(t.sty, toolItemWidth, &ToolRenderOpts{
			ToolCall:         t.toolCall,
			Result:           t.result,
			Anim:             t.anim,
			ExpandedContent:  t.expandedContent,
			Compact:          t.isCompact,
			IsSpinning:       t.isSpinning(),
			Status:           t.computeStatus(),
			NoTruncate:       t.noTruncate,
			OneLineHeader:    t.oneLineHeader,
			MessageCreatedAt: t.messageCreatedAt,
			Now:              now,
			Duration:         t.timerDuration(now),
		})

		// End the header with a marker if hooks ran for this tool call.
		// The drill-in (one-line header) lists the hooks in full instead.
		if t.result != nil && !t.oneLineHeader {
			marker := renderHookMarker(t.sty, HookOutcomesOf(t.result.Metadata))
			content = withHookMarker(content, marker, toolItemWidth)
		}

		height = lipgloss.Height(content)
		// cache the rendered content
		t.setCachedRender(content, toolItemWidth, height)
	}

	return content, height, toolItemWidth
}

// Render renders the tool message item at the given width.
func (t *baseToolMessageItem) Render(width int) string {
	return t.renderPrefixed(width, t.RawRender)
}

// renderPrefixed prefixes each line of raw's render with the focus bar,
// so an item that embeds the tool and renders more can reuse it.
func (t *baseToolMessageItem) renderPrefixed(width int, raw func(int) string) string {
	// Cache the prefixed output keyed by (width, prefix variant).
	// Bypass the cache while spinning (RawRender output is
	// frame-dependent) or while a highlight range is active.
	useCache := !t.isSpinning() && !t.isHighlighted()
	var key uint64
	if t.isCompact {
		key |= 2
	}
	if t.focused {
		key |= 1
	}
	if useCache {
		if cached, ok := t.getCachedPrefixedRender(width, key); ok {
			return cached
		}
	}
	var prefix string
	if t.focused {
		prefix = t.sty.Messages.ToolCallFocused.Render()
	} else {
		prefix = t.sty.Messages.ToolCallBlurred.Render()
	}
	lines := strings.Split(raw(width), "\n")
	for i, ln := range lines {
		lines[i] = prefix + ln
	}
	out := strings.Join(lines, "\n")
	if useCache {
		t.setCachedPrefixedRender(out, width, key)
	}
	return out
}

// ToolCall returns the tool call associated with this message item.
func (t *baseToolMessageItem) ToolCall() message.ToolCall {
	return t.toolCall
}

// SetToolCall sets the tool call associated with this message item.
func (t *baseToolMessageItem) SetToolCall(tc message.ToolCall) {
	before := expandName(t.toolCall)
	t.toolCall = tc
	if after := expandName(tc); t.expandPatterns != nil && after != before {
		t.isCompact = !config.IsToolExpanded(t.expandPatterns, after)
	}
	t.clearCache()
	t.Bump()
}

// SetResult sets the tool result associated with this message item.
func (t *baseToolMessageItem) SetResult(res *message.ToolResult) {
	t.result = res
	t.resultVersion++
	t.clearCache()
	t.Bump()
}

// SetMessageCreatedAt records when the assistant message carrying the tool
// call was created.
func (t *baseToolMessageItem) SetMessageCreatedAt(at time.Time) {
	if t.messageCreatedAt.Equal(at) {
		return
	}
	t.messageCreatedAt = at
	t.clearCache()
	t.Bump()
}

// SetToolMessageCreatedAt records when the tool call's assistant message
// was created on tool items that track it. unixSeconds is a message
// CreatedAt timestamp; zero leaves it unset.
func SetToolMessageCreatedAt(item MessageItem, unixSeconds int64) {
	if unixSeconds == 0 {
		return
	}
	if st, ok := item.(interface{ SetMessageCreatedAt(time.Time) }); ok {
		st.SetMessageCreatedAt(time.Unix(unixSeconds, 0))
	}
}

// MessageID returns the ID of the message containing this tool call.
func (t *baseToolMessageItem) MessageID() string {
	return t.messageID
}

// SetStepRunning implements [ToolMessageItem].
func (t *baseToolMessageItem) SetStepRunning(running bool) {
	if t.stepRunning == running {
		return
	}
	t.stepRunning = running
	t.clearCache()
	t.Bump()
}

// stepInFlight reports whether the call has no result yet while the step
// that made it is still running it.
func (t *baseToolMessageItem) stepInFlight() bool {
	return t.stepRunning && t.computeStatus() == ToolStatusRunning
}

// TimerCandidate implements [ToolMessageItem]. It runs for every item on
// every tick, so the cheap checks come before hasOwnTimer's JSON parse.
func (t *baseToolMessageItem) TimerCandidate() bool {
	return t.toolCall.StartedAt != 0 && t.computeStatus() == ToolStatusRunning && !t.hasOwnTimer()
}

// hasOwnTimer reports whether the tool shows its own elapsed time, so its
// header gets no duration.
func (t *baseToolMessageItem) hasOwnTimer() bool {
	switch t.toolCall.Name {
	case tools.AgenticFetchToolName, agent.TaskToolName:
		return true
	}
	return IsJobOutputWait(t.toolCall)
}

// timerDuration returns the duration the header shows at now.
func (t *baseToolMessageItem) timerDuration(now time.Time) time.Duration {
	if t.hasOwnTimer() {
		return 0
	}
	running := t.stepRunning && t.computeStatus() == ToolStatusRunning
	return toolTimerDuration(t.toolCall, t.result, running, now)
}

// SetMessageID sets the ID of the message containing this tool call.
// MessageID is metadata only and does not affect the rendered output,
// so we deliberately do not bump the version here.
func (t *baseToolMessageItem) SetMessageID(id string) {
	t.messageID = id
}

// SetStatus sets the tool status.
func (t *baseToolMessageItem) SetStatus(status ToolStatus) {
	if t.status == status {
		return
	}
	t.status = status
	t.clearCache()
	t.Bump()
}

// Status returns the effective tool status: Success or Error once a result
// has been recorded, otherwise the raw status (Running, AwaitingPermission,
// or Canceled). SetResult never updates the raw status field, so deriving
// from the result here keeps callers from having to pair Status() with
// HasResult().
func (t *baseToolMessageItem) Status() ToolStatus {
	return t.computeStatus()
}

// HasResult returns true if the result is not nil. The result arriving is
// the execution-finished signal for tool calls; ToolCall().Finished only
// means the input JSON finished streaming.
func (t *baseToolMessageItem) HasResult() bool {
	return t.result != nil
}

// computeStatus computes the effective status considering the result.
func (t *baseToolMessageItem) computeStatus() ToolStatus {
	if t.result != nil {
		if t.result.IsError {
			return ToolStatusError
		}
		return ToolStatusSuccess
	}
	return t.status
}

// isSpinning returns true if the tool should show animation.
func (t *baseToolMessageItem) isSpinning() bool {
	if t.spinningFunc != nil {
		return t.spinningFunc(SpinningState{
			ToolCall: t.toolCall,
			Result:   t.result,
			Status:   t.status,
		})
	}
	return !t.toolCall.Finished && t.status != ToolStatusCanceled
}

// SetSpinningFunc sets a custom function to determine if the tool should spin.
func (t *baseToolMessageItem) SetSpinningFunc(fn SpinningFunc) {
	t.spinningFunc = fn
}

// ToggleExpanded toggles whether the tool's content is shown in full.
func (t *baseToolMessageItem) ToggleExpanded() bool {
	t.expandedContent = !t.expandedContent
	t.clearCache()
	t.Bump()
	return t.expandedContent
}

// ToolDrillIn returns this item as a ToolMessageItem for drill-in navigation.
func (t *baseToolMessageItem) ToolDrillIn() ToolMessageItem {
	return t
}

// ToolDrillInLabel returns the tool display name for the breadcrumb.
func (t *baseToolMessageItem) ToolDrillInLabel() string {
	return oneLineSpace.Replace(prettifyToolName(t.toolCall.Name))
}

// Finished implements list.Item. A tool call is freezable once the
// tool call itself is marked finished AND a result has been recorded
// (or it has been canceled). Tools that override the spinning logic
// via spinningFunc would short-circuit live ticks; we still gate
// freezing on isSpinning to keep the contract conservative.
func (t *baseToolMessageItem) Finished() bool {
	if t.isSpinning() {
		return false
	}
	if t.status == ToolStatusCanceled {
		return true
	}
	return t.toolCall.Finished && t.result != nil
}

// HandleMouseClick implements MouseClickable.
func (t *baseToolMessageItem) HandleMouseClick(btn ansi.MouseButton, x, y int) bool {
	return btn == ansi.MouseLeft
}

// HandleKeyEvent implements KeyEventHandler.
func (t *baseToolMessageItem) HandleKeyEvent(key tea.KeyMsg) (bool, tea.Cmd) {
	switch k := key.String(); k {
	case "c", "y":
		text := t.formatToolForCopy()
		return true, common.CopyToClipboard(text, "Tool content copied to clipboard")
	case "right", "l":
		// Drill into the tool detail view, matching the agent →/l pattern.
		if toolItem := t.ToolDrillIn(); toolItem != nil {
			return true, func() tea.Msg {
				return util.ToolDrillInMsg{
					ToolItem: toolItem,
					Label:    t.ToolDrillInLabel(),
				}
			}
		}
	}
	return t.toolFile.HandleKeyEvent(key)
}

// pendingTool renders a tool that is still in progress with an animation.
func pendingTool(sty *styles.Styles, name string, anim *anim.Anim, nested bool) string {
	icon := sty.Tool.IconPending.Render()
	nameStyle := sty.Tool.NameNormal
	if nested {
		nameStyle = sty.Tool.NameNested
	}
	toolName := nameStyle.Render(oneLineSpace.Replace(name))

	var animView string
	if anim != nil {
		animView = anim.Render()
	}

	return fmt.Sprintf("%s %s %s", icon, toolName, animView)
}

func pendingToolWithParams(sty *styles.Styles, name string, anim *anim.Anim, width int, opts *ToolRenderOpts, params ...string) string {
	var suffix string
	if anim != nil {
		suffix = " " + anim.Render()
	}
	return toolHeaderWithIcon(sty, sty.Tool.IconPending.Render(), name, width-lipgloss.Width(suffix), opts, params...) + suffix
}

// toolEarlyStateContent handles error/cancelled/pending states before content rendering.
// Returns the rendered output and true if early state was handled.
func toolEarlyStateContent(sty *styles.Styles, opts *ToolRenderOpts, width int) (string, bool) {
	var msg string
	switch opts.Status {
	case ToolStatusError:
		msg = toolResultErrorContent(sty, opts.Result, width, opts.NoTruncate)
	case ToolStatusCanceled:
		msg = sty.Tool.StateCancelled.Render("Canceled.")
	case ToolStatusAwaitingPermission:
		msg = sty.Tool.StateWaiting.Render("Requesting permission...")
	case ToolStatusWaitingForRestart:
		msg = sty.Tool.StateWaiting.Render("Waiting for restart...")
	case ToolStatusRunning:
		msg = sty.Tool.StateWaiting.Render("Waiting for tool response...")
	default:
		return "", false
	}
	return msg, true
}

// toolErrorContent formats an error message with an ERROR or WARN tag, cut
// to one line.
func toolErrorContent(sty *styles.Styles, result *message.ToolResult, width int) string {
	return toolResultErrorContent(sty, result, width, false)
}

// toolResultErrorContent formats an error message with an ERROR or WARN
// tag. With noTruncate, as in the drill-in, the whole message wraps beside
// the tag instead of being cut to one line.
func toolResultErrorContent(sty *styles.Styles, result *message.ToolResult, width int, noTruncate bool) string {
	if result == nil {
		return ""
	}
	tag, msgStyle := sty.Tool.ErrorTag.Render("ERROR"), sty.Tool.ErrorMessage
	if strings.Contains(oneLineSpace.Replace(result.Content), "User denied permission") {
		tag, msgStyle = sty.Tool.WarnTag.Render("WARN"), sty.Tool.WarnMessage
	}
	tagWidth := lipgloss.Width(tag)
	if !noTruncate {
		errContent := ansi.Truncate(oneLineSpace.Replace(result.Content), width-tagWidth-3, "…")
		return fmt.Sprintf("%s %s", tag, msgStyle.Render(errContent))
	}
	errContent := stringext.NormalizeSpace(lineSpace.Replace(result.Content))
	body := msgStyle.Width(max(1, width-tagWidth-3)).Render(errContent)
	return tag + " " + indentLines(body, 0, tagWidth+1)
}

// toolIcon returns the status icon for a tool call.
// toolIcon returns the status icon for a tool call based on its status.
func toolIcon(sty *styles.Styles, status ToolStatus) string {
	switch status {
	case ToolStatusSuccess:
		return sty.Tool.IconSuccess.String()
	case ToolStatusError:
		return sty.Tool.IconError.String()
	case ToolStatusCanceled:
		return sty.Tool.IconCancelled.String()
	default:
		return sty.Tool.IconPending.String()
	}
}

// Text drawn in a tool's header or drill-in goes through one of these
// first. Tabs become four spaces before the text is measured, since Lip
// Gloss counts a tab as no columns but draws it as four. A carriage return,
// which would send the cursor back over the line, and a vertical tab or
// form feed, which many terminals treat as a line feed, become a line
// break.
var (
	// oneLineSpace also turns every line break into a space, for text held
	// to one line.
	oneLineSpace = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\v", " ", "\f", " ", "\t", "    ")
	// lineSpace keeps line breaks.
	lineSpace = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\t", "    ")
	// codeSpace keeps a file's own lines, so its line numbers hold: any
	// other break becomes a space.
	codeSpace = strings.NewReplacer("\r", " ", "\v", " ", "\f", " ")
	// hookNameSpace shows a hook name's line breaks as pilcrows, on one
	// line.
	hookNameSpace = strings.NewReplacer("\r\n", "¶", "\n", "¶", "\r", "¶", "\v", "¶", "\f", "¶", "\t", "    ")
)

// toolParamList formats tool parameters as "main (key=value, ...)" with truncation.
// When opts.ExpandedContent is true, the output wraps instead of truncating,
// unless opts.OneLineHeader holds it to one line.
func toolParamList(sty *styles.Styles, params []string, width int, opts *ToolRenderOpts) string {
	// minSpaceForMainParam is the min space required for the main param
	// if this is less that the value set we will only show the main param nothing else
	const minSpaceForMainParam = 30
	if len(params) == 0 {
		return ""
	}
	// A header kept to one line renders as if collapsed, because the
	// drill-in drops the header's line and would show any more under Output.
	if opts != nil && opts.OneLineHeader {
		collapsed := *opts
		collapsed.ExpandedContent = false
		opts = &collapsed
	}
	// A collapsed header is one line, whatever its parameters hold.
	space := oneLineSpace
	if opts != nil && opts.ExpandedContent {
		space = lineSpace
	}
	spaced := make([]string, 0, len(params))
	for _, param := range params {
		spaced = append(spaced, space.Replace(param))
	}
	params = spaced

	mainParam := params[0]

	// Build key=value pairs from remaining params (consecutive key, value pairs).
	var kvPairs []string
	for i := 1; i+1 < len(params); i += 2 {
		if params[i+1] != "" {
			kvPairs = append(kvPairs, fmt.Sprintf("%s=%s", params[i], params[i+1]))
		}
	}

	// Try to include key=value pairs if there's enough space.
	output := mainParam
	if len(kvPairs) > 0 {
		partsStr := strings.Join(kvPairs, ", ")
		if remaining := width - lipgloss.Width(partsStr) - 3; remaining >= minSpaceForMainParam {
			output = fmt.Sprintf("%s (%s)", mainParam, partsStr)
		}
	}

	if width >= 0 && (opts == nil || !opts.ExpandedContent) {
		return sty.Tool.ParamMain.Render(ansi.Truncate(output, width, "…"))
	}
	if opts != nil && opts.ExpandedContent && width > 0 && lipgloss.Width(output) > width {
		// Let Lip Gloss do the wrapping rather than wrapping and styling in
		// separate steps. A parameter is often syntax highlighted, and a
		// wrap falls wherever the width runs out, usually part-way through a
		// coloured token. Lip Gloss carries the colours that are open at the
		// break and re-opens them on the next line, on top of the parameter
		// style. Hard-wrapping first and styling after would emit only the
		// parameter colour there and drop the highlight; styling first and
		// hard-wrapping after would emit nothing there and drop both.
		return capLineWidths(sty.Tool.ParamMain.Width(width).Render(output), width)
	}
	return sty.Tool.ParamMain.Render(output)
}

// capLineWidths holds every line of s to width.
//
// Word wrapping keeps the space it broke on, so a word that ends exactly at
// the edge leaves its line a column wider than the space it was given, and
// the header spills past the pane. The space is invisible and sits before
// the closing reset, out of reach of a plain trim, so the line is cut with
// the escape sequences accounted for.
func capLineWidths(s string, width int) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "")
	}
	return strings.Join(lines, "\n")
}

// toolHeader builds the tool header line: "● ToolName params..."
// When opts.ExpandedContent is true, long parameters wrap instead of
// truncating, unless opts.OneLineHeader holds them to one line.
func toolHeader(sty *styles.Styles, status ToolStatus, name string, width int, opts *ToolRenderOpts, params ...string) string {
	icon := toolIcon(sty, status)
	return toolHeaderWithIcon(sty, icon, name, width, opts, params...)
}

// toolHeaderWithIcon builds the tool header line using a pre-rendered icon
// string. It is identical to toolHeader but accepts a custom icon instead of
// deriving one from status. Use this when the caller needs to supply a dynamic
// icon (e.g. an animated shimmer or a state-specific glyph).
func toolHeaderWithIcon(sty *styles.Styles, icon, name string, width int, opts *ToolRenderOpts, params ...string) string {
	nested := opts != nil && opts.Compact
	nameStyle := sty.Tool.NameNormal
	if nested {
		nameStyle = sty.Tool.NameNested
	}
	var duration time.Duration
	if opts != nil {
		duration = opts.Duration
	}
	toolName := nameStyle.Render(oneLineSpace.Replace(name))
	prefix := fmt.Sprintf("%s %s ", icon, toolName)
	prefixWidth := lipgloss.Width(prefix)
	suffix, remainingWidth := fitToolTimerSuffix(sty, duration, width, prefixWidth)
	if opts != nil && opts.Status == ToolStatusWaitingForRestart {
		suffix, remainingWidth = fitToolSuffix(sty.Tool.StatsSep.Render(" · ")+sty.Tool.StateWaiting.Render("waiting for restart"), width, prefixWidth)
	}
	paramsStr := toolParamList(sty, params, remainingWidth, opts)

	// When expanded, toolParamList may return multiple lines. Indent
	// continuation lines to align with the first line's param text.
	if strings.Contains(paramsStr, "\n") {
		lines := strings.Split(paramsStr, "\n")
		indent := strings.Repeat(" ", prefixWidth)
		for i := 1; i < len(lines); i++ {
			lines[i] = indent + lines[i]
		}
		return prefix + strings.Join(lines, "\n") + suffix
	}
	if paramsStr == "" && suffix != "" {
		prefix = strings.TrimSuffix(prefix, " ")
	}
	return prefix + paramsStr + suffix
}

// toolOutputPlainContent renders plain text with optional expansion support.
func toolOutputPlainContent(sty *styles.Styles, content string, width int, expanded, noTruncate bool) string {
	// A progress bar's carriage returns each end a line, so none reaches
	// the terminal.
	content = stringext.NormalizeSpace(lineSpace.Replace(content))
	lines := strings.Split(content, "\n")

	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines) // Show all
	}

	var out []string
	for i, ln := range lines {
		if i >= maxLines {
			break
		}
		if noTruncate {
			// Wrapped lines keep the one-column indent of the first.
			for _, part := range strings.Split(lipgloss.Wrap(ln, max(1, width-1), ""), "\n") {
				out = append(out, sty.Tool.ContentLine.Width(width).Render(" "+part))
			}
			continue
		}
		ln = ansi.Truncate(" "+ln, width, "…")
		out = append(out, sty.Tool.ContentLine.Width(width).Render(ln))
	}

	wasTruncated := len(lines) > maxLines

	if !expanded && wasTruncated {
		out = append(out, sty.Tool.ContentTruncation.
			Width(width).
			Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines)))
	}

	return strings.Join(out, "\n")
}

// toolOutputCodeContent renders code with syntax highlighting and line numbers.
func toolOutputCodeContent(sty *styles.Styles, path, content string, offset, width int, expanded, noTruncate bool) string {
	content = codeSpace.Replace(stringext.NormalizeSpace(content))

	lines := strings.Split(content, "\n")
	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines)
	}

	// Truncate if needed.
	displayLines := lines
	if len(lines) > maxLines {
		displayLines = lines[:maxLines]
	}

	bg := sty.Tool.ContentCodeBg
	highlighted, _ := common.SyntaxHighlight(sty, strings.Join(displayLines, "\n"), path, bg)
	highlightedLines := strings.Split(highlighted, "\n")

	// Calculate line number width.
	maxLineNumber := len(displayLines) + offset
	maxDigits := getDigits(maxLineNumber)
	numFmt := fmt.Sprintf("%%%dd", maxDigits)

	bodyWidth := width - toolBodyLeftPaddingTotal
	numWidth := lipgloss.Width(sty.Tool.ContentLineNumber.Render(fmt.Sprintf(numFmt, maxLineNumber)))
	codeWidth := max(1, bodyWidth-numWidth)

	var out []string
	for i, ln := range highlightedLines {
		lineNum := sty.Tool.ContentLineNumber.Render(fmt.Sprintf(numFmt, i+1+offset))

		// Truncate accounting for padding that will be added.
		if !noTruncate {
			ln = ansi.Truncate(ln, codeWidth-sty.Tool.ContentCodeLine.GetHorizontalPadding(), "…")
		}

		codeLine := sty.Tool.ContentCodeLine.
			Width(codeWidth).
			Render(ln)

		out = append(out, lipgloss.JoinHorizontal(lipgloss.Left, lineNum, codeLine))
	}

	// Add truncation message if needed.
	if len(lines) > maxLines && !expanded {
		out = append(
			out, sty.Tool.ContentCodeTruncation.
				Width(width).
				Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines)),
		)
	}

	return sty.Tool.Body.Render(strings.Join(out, "\n"))
}

// toolOutputImageContent renders image data with size info.
func toolOutputImageContent(sty *styles.Styles, data, mediaType string) string {
	dataSize := len(data) * 3 / 4
	sizeStr := formatSize(dataSize)

	return sty.Tool.Body.Render(fmt.Sprintf(
		"%s %s %s %s",
		sty.Tool.ResourceLoadedText.Render("Loaded Image"),
		sty.Tool.ResourceLoadedIndicator.Render(styles.ArrowRightIcon),
		sty.Tool.MediaType.Render(oneLineSpace.Replace(mediaType)),
		sty.Tool.ResourceSize.Render(sizeStr),
	))
}

// toolOutputSkillContent renders a skill loaded indicator.
func toolOutputSkillContent(sty *styles.Styles, name, description string) string {
	return sty.Tool.Body.Render(fmt.Sprintf(
		"%s %s %s %s",
		sty.Tool.ResourceLoadedText.Render("Loaded Skill"),
		sty.Tool.ResourceLoadedIndicator.Render(styles.ArrowRightIcon),
		sty.Tool.ResourceName.Render(oneLineSpace.Replace(name)),
		sty.Tool.ResourceSize.Render(oneLineSpace.Replace(description)),
	))
}

// toolOutputHookIndicator renders hook indicator lines from tool metadata.
// Returns empty string if no hook metadata is present. Hook names are
// sanitized (newlines replaced with ¶), as are matchers. In the chat the
// name, then the matcher, narrows to fit the available horizontal space
// and a line still too wide is cut with an ellipsis. With noTruncate (the
// drill-in) nothing is cut: the detail wraps beside the line, or below it.
func toolOutputHookIndicator(sty *styles.Styles, metadata string, width int, noTruncate bool) string {
	if metadata == "" {
		return ""
	}
	var meta struct {
		Hook *hooks.HookMetadata `json:"hook"`
	}
	if err := json.Unmarshal([]byte(metadata), &meta); err != nil || meta.Hook == nil {
		return ""
	}
	h := meta.Hook
	if len(h.Hooks) == 0 {
		return ""
	}
	h.Hooks = hookInfos(metadata)

	// Sanitize names (replace newlines with ¶) and matchers, and compute
	// max widths for the name, matcher, and detail columns so they align.
	// The name column is capped at maxHookNameWidth characters; in the
	// chat a longer name is cut to it, and in the drill-in it runs past.
	const maxHookNameWidth = 30
	sanitizedNames := make([]string, len(h.Hooks))
	matchers := make([]string, len(h.Hooks))
	details := make([]string, len(h.Hooks))
	maxNameWidth := 0
	maxMatcherWidth := 0
	maxDetailWidth := 0
	for i, hi := range h.Hooks {
		sanitizedNames[i] = hookNameSpace.Replace(hi.Name)
		maxNameWidth = max(maxNameWidth, lipgloss.Width(sty.Tool.HookName.Render(sanitizedNames[i])))
		matchers[i] = oneLineSpace.Replace(hi.Matcher)
		maxMatcherWidth = max(maxMatcherWidth, lipgloss.Width(sty.Tool.HookMatcher.Render(matchers[i])))
		details[i] = hookDetail(sty, hi)
		maxDetailWidth = max(maxDetailWidth, lipgloss.Width(details[i]))
	}

	// A line that's cut gives up its name, then its matcher, to keep its
	// detail, which says why. With noTruncate (the drill-in) nothing is
	// cut: fitHookLine wraps the line instead.
	maxNameWidth = min(maxNameWidth, maxHookNameWidth)
	if !noTruncate {
		maxNameWidth, maxMatcherWidth = fitHookColumns(sty, width, maxNameWidth, maxMatcherWidth, maxDetailWidth)
		for i := range matchers {
			matchers[i] = ansi.Truncate(matchers[i], maxMatcherWidth, "…")
		}
	}

	var lines []string
	for i, hi := range h.Hooks {
		name := sanitizedNames[i]
		if !noTruncate {
			name = truncateHookName(name, maxNameWidth)
		}
		line := renderHookLine(sty, hi, name, matchers[i], details[i], maxNameWidth, maxMatcherWidth)
		lines = append(lines, fitHookLine(line, details[i], width, noTruncate))
		if noTruncate && hi.Context != "" {
			lines = append(lines, indentLines(lipgloss.Wrap(sty.Tool.HookDetail.Render(hi.Context), max(1, width-stackIndent), ""), stackIndent, stackIndent))
		}
	}
	return strings.Join(lines, "\n")
}

// fitHookColumns narrows the name column, then the matcher column, until a
// hook line fits width beside a detail of detailWidth. The per-line layout
// is:
//
//	"Hook " + name(padded) + [" " + matcher(padded)] + " → " + detail
func fitHookColumns(sty *styles.Styles, width, nameWidth, matcherWidth, detailWidth int) (int, int) {
	if width <= 0 {
		return nameWidth, matcherWidth
	}
	room := width - lipgloss.Width(sty.Tool.HookLabel.Render("Hook")) - 1 -
		(1 + lipgloss.Width(sty.Tool.HookArrow.Render(styles.ArrowRightIcon)) + 1) - detailWidth
	matcherRoom := 0
	if matcherWidth > 0 {
		matcherRoom = 1 + matcherWidth
	}
	nameWidth = max(1, min(nameWidth, room-matcherRoom))
	if matcherWidth > 0 {
		matcherWidth = max(1, min(matcherWidth, room-nameWidth-1))
	}
	return nameWidth, matcherWidth
}

// fitHookLine holds a hook line to width: cut with an ellipsis, or with
// noTruncate, its detail wrapped under where it starts. When that leaves
// too little room to read it, the rest of the line wraps and the detail
// goes on the lines below, indented, so none of it is lost.
func fitHookLine(line, detail string, width int, noTruncate bool) string {
	if width <= 0 {
		return line
	}
	if !noTruncate {
		return ansi.Truncate(line, width, "…")
	}
	col := lipgloss.Width(line) - lipgloss.Width(detail)
	if width-col < minParamValueWidth {
		// The head ends with the space before the detail, which goes.
		indent := min(stackIndent, width-1)
		below := indentLines(lipgloss.Wrap(detail, width-indent, ""), indent, indent)
		return lipgloss.Wrap(ansi.Truncate(line, col-1, ""), width, "") + "\n" + below
	}
	return ansi.Truncate(line, col, "") + indentLines(lipgloss.Wrap(detail, width-col, ""), 0, col)
}

// truncateHookName truncates a hook name to fit within maxWidth cells,
// using left-truncation for absolute paths (e.g. `…/format.sh`) and
// right-truncation for everything else. Left-truncation is only applied
// when the name looks unambiguously like a path: absolute, single-line,
// and contains no spaces.
func truncateHookName(name string, maxWidth int) string {
	if ansi.StringWidth(name) <= maxWidth {
		return name
	}
	if isLikelyPath(name) {
		// ansi.TruncateLeft removes n graphemes from the start; pick n
		// so the result plus the "…" prefix fits in maxWidth.
		n := ansi.StringWidth(name) - maxWidth + 1
		return ansi.TruncateLeft(name, n, "…")
	}
	return ansi.Truncate(name, maxWidth, "…")
}

// isLikelyPath reports whether s looks unambiguously like a filesystem
// path, suitable for left-truncation. We accept absolute paths and
// relative paths that contain a separator and no shell-ish characters.
func isLikelyPath(s string) bool {
	if s == "" || strings.ContainsAny(s, " \t\n¶'\"|&;<>$`*?(){}[]\\") {
		return false
	}
	if filepath.IsAbs(s) {
		return true
	}
	return strings.Contains(s, "/")
}

// renderHookLine renders a single hook indicator line with aligned columns.
func renderHookLine(sty *styles.Styles, hi hooks.HookInfo, rawName, rawMatcher, detail string, maxNameWidth, maxMatcherWidth int) string {
	name := sty.Tool.HookName.Render(rawName)
	namePad := strings.Repeat(" ", max(0, maxNameWidth-lipgloss.Width(name)))

	var matcherPart string
	if maxMatcherWidth > 0 {
		if rawMatcher != "" {
			matcher := sty.Tool.HookMatcher.Render(rawMatcher)
			matcherPad := strings.Repeat(" ", maxMatcherWidth-lipgloss.Width(matcher))
			matcherPart = " " + matcher + matcherPad
		} else {
			matcherPart = " " + strings.Repeat(" ", maxMatcherWidth)
		}
	}

	labelStyle := sty.Tool.HookLabel
	arrowStyle := sty.Tool.HookArrow
	if hi.Skipped {
		labelStyle = sty.Tool.HookSkipped
		arrowStyle = sty.Tool.HookSkipped
	}
	if hi.Decision == "deny" {
		labelStyle = sty.Tool.HookDeniedLabel
		arrowStyle = sty.Tool.HookDeniedLabel
	}

	return fmt.Sprintf(
		"%s %s%s%s %s %s",
		labelStyle.Render("Hook"),
		name,
		namePad,
		matcherPart,
		arrowStyle.Render(styles.ArrowRightIcon),
		detail,
	)
}

// hookDetail returns the styled detail text for a single hook result: its
// outcome, then its reason when it gave one.
func hookDetail(sty *styles.Styles, hi hooks.HookInfo) string {
	reasonStyle := sty.Tool.HookDetail
	var outcome string
	switch {
	case hi.Skipped:
		outcome = sty.Tool.HookSkipped.Render("Skipped")
	case hi.Error != "":
		outcome = sty.Tool.HookWarn.Render("Failed") + " " + sty.Tool.HookDetail.Render(oneLineSpace.Replace(hi.Error))
	case hi.Halt:
		outcome, reasonStyle = sty.Tool.HookDenied.Render("Halted"), sty.Tool.HookDeniedReason
	case hi.Decision == hooks.DecisionDeny.String():
		outcome, reasonStyle = sty.Tool.HookDenied.Render("Denied"), sty.Tool.HookDeniedReason
	default:
		outcome = sty.Tool.HookOK.Render("OK")
		if hi.InputRewrite {
			outcome += " " + sty.Tool.HookRewrote.Render("Rewrote input")
		}
	}
	if hi.Reason == "" {
		return outcome
	}
	return outcome + " " + reasonStyle.Render(oneLineSpace.Replace(hi.Reason))
}

// getDigits returns the number of digits in a number.
func getDigits(n int) int {
	if n == 0 {
		return 1
	}
	if n < 0 {
		n = -n
	}
	digits := 0
	for n > 0 {
		n /= 10
		digits++
	}
	return digits
}

// formatSize formats byte size into human readable format.
func formatSize(bytes int) string {
	const (
		kb = 1024
		mb = kb * 1024
	)
	switch {
	case bytes >= mb:
		return fmt.Sprintf("%.1f MB", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%.1f KB", float64(bytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

// toolOutputDiffContent renders a diff between old and new content.
func toolOutputDiffContent(sty *styles.Styles, file, oldContent, newContent string, width int, expanded, noTruncate bool) string {
	bodyWidth := width - toolBodyLeftPaddingTotal

	formatter := common.DiffFormatter(sty).
		Before(file, oldContent).
		After(file, newContent).
		Width(bodyWidth)

	if noTruncate {
		formatter = formatter.NoTruncate()
	}

	// Use split view for wide terminals.
	if width > maxTextWidth {
		formatter = formatter.Split()
	}

	formatted := formatter.String()
	lines := strings.Split(formatted, "\n")

	// Truncate if needed.
	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines)
	}

	if len(lines) > maxLines && !expanded {
		truncMsg := sty.Tool.DiffTruncation.
			Width(bodyWidth).
			Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines))
		formatted = strings.Join(lines[:maxLines], "\n") + "\n" + truncMsg
	}

	return sty.Tool.Body.Render(formatted)
}

// formatTimeout converts timeout seconds to a duration string (e.g., "30s").
// Returns empty string if timeout is 0.
func formatTimeout(timeout int) string {
	if timeout == 0 {
		return ""
	}
	return fmt.Sprintf("%ds", timeout)
}

// formatNonZero returns string representation of non-zero integers, empty string for zero.
func formatNonZero(value int) string {
	if value == 0 {
		return ""
	}
	return fmt.Sprintf("%d", value)
}

// toolOutputMultiEditDiffContent renders a diff with optional failed edits note.
func toolOutputMultiEditDiffContent(sty *styles.Styles, file string, meta tools.MultiEditResponseMetadata, totalEdits, width int, expanded, noTruncate bool) string {
	bodyWidth := width - toolBodyLeftPaddingTotal

	formatter := common.DiffFormatter(sty).
		Before(file, meta.OldContent).
		After(file, meta.NewContent).
		Width(bodyWidth)

	if noTruncate {
		formatter = formatter.NoTruncate()
	}

	// Use split view for wide terminals.
	if width > maxTextWidth {
		formatter = formatter.Split()
	}

	formatted := formatter.String()
	lines := strings.Split(formatted, "\n")

	// Truncate if needed.
	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines)
	}

	if len(lines) > maxLines && !expanded {
		truncMsg := sty.Tool.DiffTruncation.
			Width(bodyWidth).
			Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines))
		formatted = truncMsg + "\n" + strings.Join(lines[:maxLines], "\n")
	}

	// Add failed edits note if any exist.
	if len(meta.EditsFailed) > 0 {
		noteTag := sty.Tool.NoteTag.Render("Note")
		noteMsg := fmt.Sprintf("%d of %d edits succeeded", meta.EditsApplied, totalEdits)
		note := fmt.Sprintf("%s %s", noteTag, sty.Tool.NoteMessage.Render(noteMsg))
		formatted = formatted + "\n\n" + note
	}

	return sty.Tool.Body.Render(formatted)
}

// roundedEnumerator creates a tree enumerator with rounded corners.
func roundedEnumerator(lPadding, width int) tree.Enumerator {
	if width == 0 {
		width = 2
	}
	if lPadding == 0 {
		lPadding = 1
	}
	return func(children tree.Children, index int) string {
		line := strings.Repeat("─", width)
		padding := strings.Repeat(" ", lPadding)
		if children.Length()-1 == index {
			return padding + "╰" + line
		}
		return padding + "├" + line
	}
}

// toolOutputMarkdownContent renders markdown content with optional truncation.
func toolOutputMarkdownContent(sty *styles.Styles, content string, width int, expanded, noTruncate bool) string {
	content = stringext.NormalizeSpace(lineSpace.Replace(content))

	renderer := common.QuietMarkdownRenderer(sty, width)
	mu := common.LockMarkdownRenderer(renderer)
	mu.Lock()
	rendered, err := renderer.Render(content)
	mu.Unlock()
	if err != nil {
		return toolOutputPlainContent(sty, content, width, expanded, noTruncate)
	}

	lines := strings.Split(rendered, "\n")
	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines)
	}

	var out []string
	for i, ln := range lines {
		if i >= maxLines {
			break
		}
		out = append(out, ln)
	}

	if len(lines) > maxLines && !expanded {
		out = append(
			out, sty.Tool.ContentTruncation.
				Width(width).
				Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines)),
		)
	}

	return sty.Tool.Body.Render(strings.Join(out, "\n"))
}

// formatToolForCopy formats the tool call for clipboard copying.
func (t *baseToolMessageItem) formatToolForCopy() string {
	var parts []string

	toolName := prettifyToolName(t.toolCall.Name)
	parts = append(parts, fmt.Sprintf("## %s Tool Call", toolName))

	if t.toolCall.Input != "" {
		params := t.formatParametersForCopy()
		if params != "" {
			parts = append(parts, "### Parameters:")
			parts = append(parts, params)
		}
	}

	if t.result != nil && t.result.ToolCallID != "" {
		if t.result.IsError {
			parts = append(parts, "### Error:")
			parts = append(parts, t.result.Content)
		} else {
			parts = append(parts, "### Result:")
			content := t.formatResultForCopy()
			if content != "" {
				parts = append(parts, content)
			}
		}
	} else if t.status == ToolStatusCanceled {
		parts = append(parts, "### Status:")
		parts = append(parts, "Cancelled")
	} else {
		parts = append(parts, "### Status:")
		parts = append(parts, "Pending...")
	}

	return strings.Join(parts, "\n\n")
}

// formatParametersForCopy formats tool parameters for clipboard copying.
func (t *baseToolMessageItem) formatParametersForCopy() string {
	switch t.toolCall.Name {
	case tools.BashToolName:
		var params tools.BashParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			cmd := strings.ReplaceAll(params.Command, "\n", " ")
			cmd = strings.ReplaceAll(cmd, "\t", "    ")
			return fmt.Sprintf("**Command:** %s", cmd)
		}
	case tools.ViewToolName:
		var params tools.ViewParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			if params.SkillName != "" {
				return fmt.Sprintf("**Skill:** %s", params.SkillName)
			}
			if params.FilePath == "" {
				return ""
			}
			var parts []string
			parts = append(parts, fmt.Sprintf("**File:** %s", fsext.PrettyPath(params.FilePath)))
			if params.Limit > 0 {
				parts = append(parts, fmt.Sprintf("**Limit:** %d", params.Limit))
			}
			if params.Offset > 0 {
				parts = append(parts, fmt.Sprintf("**Offset:** %d", params.Offset))
			}
			return strings.Join(parts, "\n")
		}
	case tools.EditToolName:
		var params tools.EditParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			return fmt.Sprintf("**File:** %s", fsext.PrettyPath(params.FilePath))
		}
	case tools.MultiEditToolName:
		var params tools.MultiEditParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**File:** %s", fsext.PrettyPath(params.FilePath)))
			parts = append(parts, fmt.Sprintf("**Edits:** %d", len(params.Edits)))
			return strings.Join(parts, "\n")
		}
	case tools.WriteToolName:
		var params tools.WriteParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			return fmt.Sprintf("**File:** %s", fsext.PrettyPath(params.FilePath))
		}
	case tools.FetchToolName:
		var params tools.FetchParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**URL:** %s", params.URL))
			if params.Format != "" {
				parts = append(parts, fmt.Sprintf("**Format:** %s", params.Format))
			}
			if params.Timeout > 0 {
				parts = append(parts, fmt.Sprintf("**Timeout:** %ds", params.Timeout))
			}
			return strings.Join(parts, "\n")
		}
	case tools.AgenticFetchToolName:
		var params tools.AgenticFetchParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			if params.URL != "" {
				parts = append(parts, fmt.Sprintf("**URL:** %s", params.URL))
			}
			if params.Prompt != "" {
				parts = append(parts, fmt.Sprintf("**Prompt:** %s", params.Prompt))
			}
			return strings.Join(parts, "\n")
		}
	case tools.WebFetchToolName:
		var params tools.WebFetchParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			return fmt.Sprintf("**URL:** %s", params.URL)
		}
	case tools.GrepToolName:
		var params tools.GrepParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**Pattern:** %s", params.Pattern))
			if params.Path != "" {
				parts = append(parts, fmt.Sprintf("**Path:** %s", params.Path))
			}
			if params.Include != "" {
				parts = append(parts, fmt.Sprintf("**Include:** %s", params.Include))
			}
			if params.LiteralText {
				parts = append(parts, "**Literal:** true")
			}
			return strings.Join(parts, "\n")
		}
	case tools.GlobToolName:
		var params tools.GlobParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**Pattern:** %s", params.Pattern))
			if params.Path != "" {
				parts = append(parts, fmt.Sprintf("**Path:** %s", params.Path))
			}
			return strings.Join(parts, "\n")
		}
	case tools.LSToolName:
		var params tools.LSParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			path := params.Path
			if path == "" {
				path = "."
			}
			return fmt.Sprintf("**Path:** %s", fsext.PrettyPath(path))
		}
	case tools.DownloadToolName:
		var params tools.DownloadParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**URL:** %s", params.URL))
			parts = append(parts, fmt.Sprintf("**File Path:** %s", fsext.PrettyPath(params.FilePath)))
			if params.Timeout > 0 {
				parts = append(parts, fmt.Sprintf("**Timeout:** %s", (time.Duration(params.Timeout)*time.Second).String()))
			}
			return strings.Join(parts, "\n")
		}
	case tools.SourcegraphToolName:
		var params tools.SourcegraphParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**Query:** %s", params.Query))
			if params.Count > 0 {
				parts = append(parts, fmt.Sprintf("**Count:** %d", params.Count))
			}
			if params.ContextWindow > 0 {
				parts = append(parts, fmt.Sprintf("**Context:** %d", params.ContextWindow))
			}
			return strings.Join(parts, "\n")
		}
	case tools.DiagnosticsToolName:
		return "**Project:** diagnostics"
	case agent.TaskToolName:
		var params agent.TaskParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			model := params.Model
			if model == "" && t.modelFunc != nil {
				model = t.modelFunc()
			}
			name := agentDisplayName(params.SubagentType, params.Description, model)
			return fmt.Sprintf("**Agent:** %s\n**Task:** %s", name, params.Prompt)
		}
	}

	var params map[string]any
	if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
		var parts []string
		for key, value := range params {
			displayKey := strings.ReplaceAll(key, "_", " ")
			if len(displayKey) > 0 {
				displayKey = strings.ToUpper(displayKey[:1]) + displayKey[1:]
			}
			parts = append(parts, fmt.Sprintf("**%s:** %v", displayKey, value))
		}
		return strings.Join(parts, "\n")
	}

	return ""
}

// formatResultForCopy formats tool results for clipboard copying.
func (t *baseToolMessageItem) formatResultForCopy() string {
	if t.result == nil {
		return ""
	}

	if t.result.Data != "" {
		if strings.HasPrefix(t.result.MIMEType, "image/") {
			return fmt.Sprintf("[Image: %s]", t.result.MIMEType)
		}
		return fmt.Sprintf("[Media: %s]", t.result.MIMEType)
	}

	switch t.toolCall.Name {
	case tools.BashToolName:
		return t.formatBashResultForCopy()
	case tools.ViewToolName:
		return t.formatViewResultForCopy()
	case tools.EditToolName:
		return t.formatEditResultForCopy()
	case tools.MultiEditToolName:
		return t.formatMultiEditResultForCopy()
	case tools.WriteToolName:
		return t.formatWriteResultForCopy()
	case tools.FetchToolName:
		return t.formatFetchResultForCopy()
	case tools.AgenticFetchToolName:
		return t.formatAgenticFetchResultForCopy()
	case tools.WebFetchToolName:
		return t.formatWebFetchResultForCopy()
	case agent.TaskToolName:
		return t.formatAgentResultForCopy()
	case tools.DownloadToolName, tools.GrepToolName, tools.GlobToolName, tools.LSToolName, tools.SourcegraphToolName, tools.DiagnosticsToolName, tools.TodosToolName:
		return fmt.Sprintf("```\n%s\n```", t.result.Content)
	default:
		return t.result.Content
	}
}

// formatBashResultForCopy formats bash tool results for clipboard.
func (t *baseToolMessageItem) formatBashResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var meta tools.BashResponseMetadata
	if t.result.Metadata != "" {
		json.Unmarshal([]byte(t.result.Metadata), &meta)
	}

	output := meta.Output
	if output == "" && t.result.Content != tools.BashNoOutput {
		output = t.result.Content
	}

	if output == "" {
		return ""
	}

	return fmt.Sprintf("```bash\n%s\n```", output)
}

// formatViewResultForCopy formats view tool results for clipboard.
func (t *baseToolMessageItem) formatViewResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var meta tools.ViewResponseMetadata
	if t.result.Metadata != "" {
		json.Unmarshal([]byte(t.result.Metadata), &meta)
	}

	if meta.Content == "" {
		return t.result.Content
	}

	lang := ""
	if meta.FilePath != "" {
		ext := strings.ToLower(filepath.Ext(meta.FilePath))
		switch ext {
		case ".go":
			lang = "go"
		case ".js", ".mjs":
			lang = "javascript"
		case ".ts":
			lang = "typescript"
		case ".py":
			lang = "python"
		case ".rs":
			lang = "rust"
		case ".java":
			lang = "java"
		case ".c":
			lang = "c"
		case ".cpp", ".cc", ".cxx":
			lang = "cpp"
		case ".sh", ".bash":
			lang = "bash"
		case ".json":
			lang = "json"
		case ".yaml", ".yml":
			lang = "yaml"
		case ".xml":
			lang = "xml"
		case ".html":
			lang = "html"
		case ".css":
			lang = "css"
		case ".md":
			lang = "markdown"
		}
	}

	var result strings.Builder
	if lang != "" {
		fmt.Fprintf(&result, "```%s\n", lang)
	} else {
		result.WriteString("```\n")
	}
	result.WriteString(meta.Content)
	result.WriteString("\n```")

	return result.String()
}

// formatEditResultForCopy formats edit tool results for clipboard.
func (t *baseToolMessageItem) formatEditResultForCopy() string {
	if t.result == nil || t.result.Metadata == "" {
		if t.result != nil {
			return t.result.Content
		}
		return ""
	}

	var meta tools.EditResponseMetadata
	if json.Unmarshal([]byte(t.result.Metadata), &meta) != nil {
		return t.result.Content
	}

	var params tools.EditParams
	json.Unmarshal([]byte(t.toolCall.Input), &params)

	var result strings.Builder

	if meta.OldContent != "" || meta.NewContent != "" {
		fileName := params.FilePath
		if fileName != "" {
			fileName = fsext.PrettyPath(fileName)
		}
		diffContent, additions, removals := diff.GenerateDiff(meta.OldContent, meta.NewContent, fileName)

		fmt.Fprintf(&result, "Changes: +%d -%d\n", additions, removals)
		result.WriteString("```diff\n")
		result.WriteString(diffContent)
		result.WriteString("\n```")
	}

	return result.String()
}

// formatMultiEditResultForCopy formats multi-edit tool results for clipboard.
func (t *baseToolMessageItem) formatMultiEditResultForCopy() string {
	if t.result == nil || t.result.Metadata == "" {
		if t.result != nil {
			return t.result.Content
		}
		return ""
	}

	var meta tools.MultiEditResponseMetadata
	if json.Unmarshal([]byte(t.result.Metadata), &meta) != nil {
		return t.result.Content
	}

	var params tools.MultiEditParams
	json.Unmarshal([]byte(t.toolCall.Input), &params)

	var result strings.Builder
	if meta.OldContent != "" || meta.NewContent != "" {
		fileName := params.FilePath
		if fileName != "" {
			fileName = fsext.PrettyPath(fileName)
		}
		diffContent, additions, removals := diff.GenerateDiff(meta.OldContent, meta.NewContent, fileName)

		fmt.Fprintf(&result, "Changes: +%d -%d\n", additions, removals)
		result.WriteString("```diff\n")
		result.WriteString(diffContent)
		result.WriteString("\n```")
	}

	return result.String()
}

// formatWriteResultForCopy formats write tool results for clipboard.
func (t *baseToolMessageItem) formatWriteResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var params tools.WriteParams
	if json.Unmarshal([]byte(t.toolCall.Input), &params) != nil {
		return t.result.Content
	}

	lang := ""
	if params.FilePath != "" {
		ext := strings.ToLower(filepath.Ext(params.FilePath))
		switch ext {
		case ".go":
			lang = "go"
		case ".js", ".mjs":
			lang = "javascript"
		case ".ts":
			lang = "typescript"
		case ".py":
			lang = "python"
		case ".rs":
			lang = "rust"
		case ".java":
			lang = "java"
		case ".c":
			lang = "c"
		case ".cpp", ".cc", ".cxx":
			lang = "cpp"
		case ".sh", ".bash":
			lang = "bash"
		case ".json":
			lang = "json"
		case ".yaml", ".yml":
			lang = "yaml"
		case ".xml":
			lang = "xml"
		case ".html":
			lang = "html"
		case ".css":
			lang = "css"
		case ".md":
			lang = "markdown"
		}
	}

	var result strings.Builder
	fmt.Fprintf(&result, "File: %s\n", fsext.PrettyPath(params.FilePath))
	if lang != "" {
		fmt.Fprintf(&result, "```%s\n", lang)
	} else {
		result.WriteString("```\n")
	}
	result.WriteString(params.Content)
	result.WriteString("\n```")

	return result.String()
}

// formatFetchResultForCopy formats fetch tool results for clipboard.
func (t *baseToolMessageItem) formatFetchResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var params tools.FetchParams
	if json.Unmarshal([]byte(t.toolCall.Input), &params) != nil {
		return t.result.Content
	}

	var result strings.Builder
	if params.URL != "" {
		fmt.Fprintf(&result, "URL: %s\n", params.URL)
	}
	if params.Format != "" {
		fmt.Fprintf(&result, "Format: %s\n", params.Format)
	}
	if params.Timeout > 0 {
		fmt.Fprintf(&result, "Timeout: %ds\n", params.Timeout)
	}
	result.WriteString("\n")

	result.WriteString(t.result.Content)

	return result.String()
}

// formatAgenticFetchResultForCopy formats agentic fetch tool results for clipboard.
func (t *baseToolMessageItem) formatAgenticFetchResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var params tools.AgenticFetchParams
	if json.Unmarshal([]byte(t.toolCall.Input), &params) != nil {
		return t.result.Content
	}

	var result strings.Builder
	if params.URL != "" {
		fmt.Fprintf(&result, "URL: %s\n", params.URL)
	}
	if params.Prompt != "" {
		fmt.Fprintf(&result, "Prompt: %s\n\n", params.Prompt)
	}

	result.WriteString("```markdown\n")
	result.WriteString(t.result.Content)
	result.WriteString("\n```")

	return result.String()
}

// formatWebFetchResultForCopy formats web fetch tool results for clipboard.
func (t *baseToolMessageItem) formatWebFetchResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var params tools.WebFetchParams
	if json.Unmarshal([]byte(t.toolCall.Input), &params) != nil {
		return t.result.Content
	}

	var result strings.Builder
	fmt.Fprintf(&result, "URL: %s\n\n", params.URL)
	result.WriteString("```markdown\n")
	result.WriteString(t.result.Content)
	result.WriteString("\n```")

	return result.String()
}

// formatAgentResultForCopy formats agent tool results for clipboard.
func (t *baseToolMessageItem) formatAgentResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var result strings.Builder

	if t.result.Content != "" {
		fmt.Fprintf(&result, "```markdown\n%s\n```", t.result.Content)
	}

	return result.String()
}

// prettifyToolName returns a human-readable name for tool names.
func prettifyToolName(name string) string {
	switch name {
	case agent.TaskToolName:
		return "Task"
	case tools.BashToolName:
		return "Bash"
	case tools.JobOutputToolName:
		return "Job: Output"
	case tools.JobKillToolName:
		return "Job: Kill"
	case tools.DownloadToolName:
		return "Download"
	case tools.EditToolName:
		return "Edit"
	case tools.MultiEditToolName:
		return "Multi-Edit"
	case tools.FetchToolName:
		return "Fetch"
	case tools.AgenticFetchToolName:
		return "Agentic Fetch"
	case tools.WebFetchToolName:
		return "Fetch"
	case tools.WebSearchToolName:
		return "Search"
	case tools.GlobToolName:
		return "Glob"
	case tools.GrepToolName:
		return "Grep"
	case tools.LSToolName:
		return "List"
	case tools.SourcegraphToolName:
		return "Sourcegraph"
	case tools.TodosToolName:
		return "To-Do"
	case tools.ViewToolName:
		return "View"
	case tools.WriteToolName:
		return "Write"
	default:
		return humanizedToolName(name)
	}
}
