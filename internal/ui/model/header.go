package model

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/fsext"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/logo"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

const (
	minHeaderDiags       = 3
	leftPadding          = 1
	rightPadding         = 1
	diagToDetailsSpacing = 1 // space between diagonal pattern and details section
	minHeaderTitleWidth  = 12
)

type header struct {
	// cached logo and compact logo
	logo        string
	compactLogo string
	gradRamp    []color.Color

	com     *common.Common
	width   int
	compact bool
}

// newHeader creates a new header model.
func newHeader(com *common.Common) *header {
	h := &header{
		com: com,
	}
	h.refresh()
	return h
}

// refresh rebuilds cached logo strings using the current styles. Call
// after the theme changes.
func (h *header) refresh() {
	t := h.com.Styles
	gradA, gradB := logo.RandomPalette()
	h.gradRamp = lipgloss.Blend1D(64, gradA, gradB)
	h.compactLogo = styles.ApplyBoldForegroundGrad(t.Header.LogoGradCanvas, "ANVIL", gradA, gradB) + " "
	// Force drawHeader to re-render the wide logo on the next frame.
	h.width = 0
	h.logo = ""
}

// headerChip is a state chip in the header. A pinned chip is dropped only
// once nothing else is left to drop.
type headerChip struct {
	text   string
	pinned bool
}

// chipGap separates the chips from each other and from the details.
const chipGap = "  "

func joinChips(chips []headerChip) string {
	texts := make([]string, len(chips))
	for i, c := range chips {
		texts[i] = c.text
	}
	return strings.Join(texts, chipGap)
}

// drawHeader draws the header for the given session. In the compact
// header, chips sit left of the details.
func (h *header) drawHeader(
	scr uv.Screen,
	area uv.Rectangle,
	session *session.Session,
	compact bool,
	detailsOpen bool,
	width int,
	chips []headerChip,
) {
	t := h.com.Styles
	if width != h.width || compact != h.compact {
		h.logo = renderLogo(h.com.Styles, compact, width)
	}

	h.width = width
	h.compact = compact

	if !compact || session == nil {
		uv.NewStyledString(h.logo).Draw(scr, area)
		return
	}

	if session.ID == "" {
		return
	}

	lspErrorCount := 0
	for _, info := range h.com.Workspace.LSPGetStates() {
		lspErrorCount += info.DiagnosticCount
	}
	line := h.compactLine(session, lspErrorCount, detailsOpen, width)
	if len(chips) > 0 {
		line = h.compactLineWithChips(session, lspErrorCount, detailsOpen, width, chips)
	}
	view := uv.NewStyledString(
		t.Header.Wrapper.Padding(0, rightPadding, 0, leftPadding).Render(line))
	view.Draw(scr, area)
}

// compactLine is the compact header without chips: the title keeps
// minHeaderTitleWidth columns, cut from the right, before the details are
// cut.
func (h *header) compactLine(session *session.Session, lspErrorCount int, detailsOpen bool, width int) string {
	t := h.com.Styles
	var b strings.Builder
	b.WriteString(h.compactLogo)

	availDetailWidth := width - leftPadding - rightPadding - lipgloss.Width(b.String()) - minHeaderDiags - diagToDetailsSpacing
	details := renderHeaderDetails(
		h.com,
		session,
		lspErrorCount,
		detailsOpen,
		availDetailWidth,
	)

	if title := headerSessionTitle(session); title != "" {
		// The logo already ends in a space, so the title is framed by a
		// "• " prefix and a trailing space.
		const titleSeparator = "• "
		titleOverhead := ansi.StringWidth(titleSeparator) + 1
		titleBudget := availDetailWidth - lipgloss.Width(details) - titleOverhead
		if titleBudget < minHeaderTitleWidth {
			titleBudget = min(minHeaderTitleWidth, ansi.StringWidth(title), max(0, availDetailWidth-titleOverhead))
			details = renderHeaderDetails(
				h.com,
				session,
				lspErrorCount,
				detailsOpen,
				availDetailWidth-titleBudget-titleOverhead,
			)
		}
		if titleBudget > 0 {
			title = ansi.Truncate(title, titleBudget, "…")
			b.WriteString(t.Header.Separator.Render(titleSeparator))
			b.WriteString(t.Header.SessionTitle.Render(title))
			b.WriteString(" ")
		}
	}

	remainingWidth := width -
		lipgloss.Width(b.String()) -
		lipgloss.Width(details) -
		leftPadding -
		rightPadding -
		diagToDetailsSpacing

	if remainingWidth > 0 {
		b.WriteString(logo.SparkField(max(minHeaderDiags, remainingWidth), 0, h.gradRamp))
		b.WriteString(" ")
	}

	b.WriteString(details)
	return b.String()
}

// compactLineWithChips is the compact header with chips. As it narrows it
// drops, in order, the sparkle, the title (down to nothing), the ctrl+d
// hint and the unpinned chips from the last, and only then cuts the
// details.
func (h *header) compactLineWithChips(session *session.Session, lspErrorCount int, detailsOpen bool, width int, chips []headerChip) string {
	t := h.com.Styles
	var b strings.Builder
	b.WriteString(h.compactLogo)

	avail := width - leftPadding - rightPadding - lipgloss.Width(b.String())
	details := headerDetails(h.com, session, lspErrorCount, detailsOpen, true)
	// rest is the chips and details, right of the title and sparkle.
	rest := func() int {
		if len(chips) == 0 {
			return lipgloss.Width(details)
		}
		return lipgloss.Width(joinChips(chips)) + len(chipGap) + lipgloss.Width(details)
	}

	// The logo already ends in a space, so the title is framed by a "• "
	// prefix and a trailing space.
	const titleSeparator = "• "
	titleOverhead := ansi.StringWidth(titleSeparator) + 1
	title := headerSessionTitle(session)
	if titleBudget := avail - rest() - titleOverhead; title != "" && titleBudget > 0 {
		title = ansi.Truncate(title, titleBudget, "…")
		b.WriteString(t.Header.Separator.Render(titleSeparator))
		b.WriteString(t.Header.SessionTitle.Render(title))
		b.WriteString(" ")
		avail -= titleOverhead + ansi.StringWidth(title)
	} else if rest() > avail {
		details = headerDetails(h.com, session, lspErrorCount, detailsOpen, false)
		for len(chips) > 0 && !chips[len(chips)-1].pinned && rest() > avail {
			chips = chips[:len(chips)-1]
		}
	}

	if spark := avail - rest() - diagToDetailsSpacing; spark > 0 {
		b.WriteString(logo.SparkField(spark, 0, h.gradRamp))
		b.WriteString(" ")
	}
	if len(chips) > 0 {
		b.WriteString(joinChips(chips) + chipGap)
	}
	b.WriteString(details)

	return ansi.Truncate(b.String(), max(0, width-leftPadding-rightPadding), "…")
}

// headerSessionTitle returns the session title to show in the compact
// header, or an empty string when the session still has a placeholder name.
func headerSessionTitle(session *session.Session) string {
	title := strings.TrimSpace(session.Title)
	switch title {
	case "", agent.DefaultSessionName, "New Session":
		return ""
	}
	return strings.Join(strings.Fields(title), " ")
}

// renderHeaderDetails renders the details section of the header, cut to
// availWidth.
func renderHeaderDetails(
	com *common.Common,
	session *session.Session,
	lspErrorCount int,
	detailsOpen bool,
	availWidth int,
) string {
	return ansi.Truncate(headerDetails(com, session, lspErrorCount, detailsOpen, true), max(0, availWidth), "…")
}

// headerDetails renders the details section of the header: the working
// directory, LSP errors, context use and, with hint, the ctrl+d hint.
func headerDetails(
	com *common.Common,
	session *session.Session,
	lspErrorCount int,
	detailsOpen bool,
	hint bool,
) string {
	t := com.Styles

	var parts []string

	if lspErrorCount > 0 {
		parts = append(parts, t.LSP.ErrorDiagnostic.Render(fmt.Sprintf("%s%d", styles.LSPErrorIcon, lspErrorCount)))
	}

	model := com.Config().GetModelByType(config.SelectedModelTypeLarge)
	if session != nil && model != nil && model.ContextWindow > 0 {
		percentage := (float64(session.CompletionTokens+session.PromptTokens) / float64(model.ContextWindow)) * 100
		percentageText := fmt.Sprintf("%d%%", int(percentage))
		if session.EstimatedUsage {
			percentageText = "~" + percentageText
		}
		formattedPercentage := t.Header.Percentage.Render(percentageText)
		parts = append(parts, formattedPercentage)
	}

	const keystroke = "ctrl+d"
	switch {
	case !hint:
	case detailsOpen:
		parts = append(parts, t.Header.Keystroke.Render(keystroke)+t.Header.KeystrokeTip.Render(" close"))
	default:
		parts = append(parts, t.Header.Keystroke.Render(keystroke)+t.Header.KeystrokeTip.Render(" open "))
	}

	dot := t.Header.Separator.Render(" • ")
	var metadata string
	if len(parts) > 0 {
		metadata = dot + strings.Join(parts, dot)
	}

	const dirTrimLimit = 4
	cwd := fsext.DirTrim(fsext.PrettyPath(com.Workspace.WorkingDir()), dirTrimLimit)
	cwd = t.Header.WorkingDir.Render(cwd)

	return cwd + metadata
}
