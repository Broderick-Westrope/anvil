package chat

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// JobEventMessageItem renders a background job notice (a job_event user
// message) as a compact, muted block: one header line per event in the
// style of the job tool headers, with completion tails shown only when
// expanded. Wake-started turns begin with this notice.
type JobEventMessageItem struct {
	*list.Versioned
	*highlightableMessageItem
	*cachedMessageItem
	*focusableMessageItem

	message  *message.Message
	sty      *styles.Styles
	expanded bool
	// leads is set on the chief's own notices, whose subagents are leads.
	leads bool
}

var _ Expandable = (*JobEventMessageItem)(nil)

// NewJobEventMessageItem creates a new JobEventMessageItem.
func NewJobEventMessageItem(sty *styles.Styles, msg *message.Message) MessageItem {
	v := list.NewVersioned()
	return &JobEventMessageItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		cachedMessageItem:        &cachedMessageItem{},
		focusableMessageItem:     newFocusableMessageItem(v),
		message:                  msg,
		sty:                      sty,
	}
}

// ID implements MessageItem.
func (j *JobEventMessageItem) ID() string {
	return j.message.ID
}

// Finished implements list.Item. Notices are immutable once persisted.
func (j *JobEventMessageItem) Finished() bool {
	return true
}

// ToggleExpanded implements Expandable.
func (j *JobEventMessageItem) ToggleExpanded() bool {
	j.expanded = !j.expanded
	j.clearCache()
	j.Bump()
	return j.expanded
}

// SelectionSource implements [list.SourceSelectable].
func (j *JobEventMessageItem) SelectionSource() string {
	return strings.Join(noticeBody(j.message.Content().Text), "\n")
}

// RawRender implements [MessageItem].
func (j *JobEventMessageItem) RawRender(width int) string {
	itemWidth := width - MessageLeftPaddingTotal
	content, height, ok := j.getCachedRender(itemWidth)
	if !ok {
		content = renderJobNotice(j.sty, j.message.Content().Text, itemWidth, j.expanded, j.leads)
		height = lipgloss.Height(content)
		j.setCachedRender(content, itemWidth, height)
	}
	return j.renderHighlighted(content, itemWidth, height)
}

// Render implements MessageItem.
func (j *JobEventMessageItem) Render(width int) string {
	useCache := !j.isHighlighted()
	var key uint64
	if j.focused {
		key = 1
	}
	if useCache {
		if cached, ok := j.getCachedPrefixedRender(width, key); ok {
			return cached
		}
	}
	prefix := j.sty.Messages.ToolCallBlurred.Render()
	if j.focused {
		prefix = j.sty.Messages.ToolCallFocused.Render()
	}
	lines := strings.Split(j.RawRender(width), "\n")
	for i, ln := range lines {
		lines[i] = prefix + ln
	}
	out := strings.Join(lines, "\n")
	if useCache {
		j.setCachedPrefixedRender(out, width, key)
	}
	return out
}

var (
	noticeCompletedRe = regexp.MustCompile(`^- Job (\S+) (?:completed, exit (-?\d+)|ended, ([^()]+?)) \(([^)]*)\): (.*?)(?: Last lines:)?$`)
	noticeMatchedRe   = regexp.MustCompile(`^- Job (\S+) printed a line matching your watch \(([^)]*)\): (.*)$`)
	noticeSubagentRe  = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^- ((?:Subagent|Lead) .* (` + subagentEndStates() + `):?)$`)
	})
)

// subagentEndStatus is the header icon status for each way a background
// subagent can end, on its task call's item and in its parent's notice.
var subagentEndStatus = map[session.SubagentCallState]ToolStatus{
	session.SubagentCallCompleted:   ToolStatusSuccess,
	session.SubagentCallFailed:      ToolStatusError,
	session.SubagentCallInterrupted: ToolStatusError,
	session.SubagentCallCancelled:   ToolStatusCanceled,
}

// subagentEndStates is the regexp alternation of subagentEndStatus's
// states.
func subagentEndStates() string {
	var states []string
	for _, state := range slices.Sorted(maps.Keys(subagentEndStatus)) {
		states = append(states, regexp.QuoteMeta(string(state)))
	}
	return strings.Join(states, "|")
}

// noticeBody returns the notice's lines without the reminder wrapper, the
// section titles and the chief's wake reminder, with a subagent's block
// about its background jobs as one tidy line.
func noticeBody(text string) []string {
	var lines []string
	for line := range strings.SplitSeq(jobevents.TidyJobsBlocks(strings.TrimSpace(text)), "\n") {
		switch strings.TrimSpace(line) {
		case "<system_reminder>", "</system_reminder>", jobevents.JobsTitle, jobevents.ResultsTitle,
			jobevents.QuestionsTitle, jobevents.UpdatesTitle, "":
			continue
		}
		if strings.HasPrefix(line, jobevents.ChiefWakeClosingPrefix) {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// renderJobNotice renders a job_event notice. Event lines become job
// headers; indented tail lines are shown only when expanded, except under
// a lead's question, which is always shown in full. A subagent's result and
// a question are prose, so their lines wrap; a job's tail lines are output,
// so they're cut at the width. With leads, a lead's result is labelled as
// the lead's, as the chief window labels its task cards.
func renderJobNotice(sty *styles.Styles, text string, width int, expanded, leads bool) string {
	var out []string
	var prose, question bool
	for _, line := range noticeBody(text) {
		switch {
		case line == jobevents.CarriedPreamble:
			out = append(out, sty.Tool.JobID.Render(ansi.Wrap(line, max(width, 1), "")))
		case strings.HasPrefix(line, "- "):
			question = noticeQuestionRe.MatchString(line)
			prose = question || strings.HasPrefix(line, "- Subagent ")
			switch {
			case question:
				out = append(out, leadQuestionHeader(sty, line, width))
			case leads:
				out = append(out, jobNoticeHeader(sty, leadResultLine(line), width))
			default:
				out = append(out, jobNoticeHeader(sty, line, width))
			}
		case strings.HasPrefix(line, "  ") && !expanded && !question:
			// Tail lines are hidden while collapsed.
		case strings.HasPrefix(line, "  "):
			body := oneLineSpace.Replace(strings.TrimPrefix(line, "  "))
			if prose {
				wrapped := ansi.Wrap(body, max(width-4, 1), "")
				out = append(out, sty.Tool.JobID.Render(lipgloss.NewStyle().PaddingLeft(4).Render(wrapped)))
				continue
			}
			out = append(out, sty.Tool.JobID.Render(ansi.Truncate("    "+body, width, "…")))
		default:
			out = append(out, sty.Tool.JobID.Render(ansi.Truncate(oneLineSpace.Replace(line), width, "…")))
		}
	}
	return strings.Join(out, "\n")
}

// noticeLeadResultRe matches the header of a lead's result, with its
// handle, description and how it ended.
var noticeLeadResultRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^- Subagent (\S+) \(lead(?:, (.*))?\) (` + subagentEndStates() + `):$`)
})

// leadResultLine is line, a notice's header, as the lead's when it's a
// lead's result: "- Lead <handle> ("<description>") completed".
func leadResultLine(line string) string {
	m := noticeLeadResultRe().FindStringSubmatch(line)
	if m == nil {
		return line
	}
	if m[2] == "" {
		return fmt.Sprintf("- Lead %s %s", m[1], m[3])
	}
	return fmt.Sprintf("- Lead %s (%s) %s", m[1], m[2], m[3])
}

// noticeQuestionRe matches the header of a lead's question to the chief.
var noticeQuestionRe = regexp.MustCompile(`^- Lead \S+ \(.*\) asks, question q\d+:$`)

// leadQuestionHeader renders a question's header line behind a "?".
func leadQuestionHeader(sty *styles.Styles, line string, width int) string {
	header := oneLineSpace.Replace(strings.TrimPrefix(line, "- "))
	return sty.Leads.NeedsYou.Render("?") + " " + sty.Tool.JobDescription.Render(ansi.Truncate(header, max(width-2, 1), "…"))
}

// jobNoticeHeader renders one event line like a compact job tool header:
// "● Job (Completed) ID 019 exit 1 · 9m14s label".
func jobNoticeHeader(sty *styles.Styles, line string, width int) string {
	var icon, action, jobID, detail, description string
	if m := noticeCompletedRe.FindStringSubmatch(line); m != nil {
		icon = toolIcon(sty, ToolStatusSuccess)
		if m[2] != "0" {
			icon = toolIcon(sty, ToolStatusError)
		}
		action, jobID, description = "Completed", m[1], strings.TrimSuffix(m[5], ".")
		if m[3] != "" {
			action, detail = "Ended", fmt.Sprintf("%s · %s", m[3], m[4])
		} else {
			detail = fmt.Sprintf("exit %s · %s", m[2], m[4])
		}
	} else if m := noticeMatchedRe.FindStringSubmatch(line); m != nil {
		icon = toolIcon(sty, ToolStatusRunning)
		action, jobID, detail, description = "Watch", m[1], m[2], m[3]
	} else if m := noticeSubagentRe().FindStringSubmatch(line); m != nil {
		icon := toolIcon(sty, subagentEndStatus[session.SubagentCallState(m[2])])
		return icon + " " + sty.Tool.JobDescription.Render(ansi.Truncate(oneLineSpace.Replace(m[1]), width-lipgloss.Width(icon)-1, "…"))
	} else {
		return sty.Tool.JobDescription.Render(ansi.Truncate(oneLineSpace.Replace(strings.TrimPrefix(line, "- ")), width, "…"))
	}

	prefix := fmt.Sprintf("%s %s %s %s %s", icon,
		sty.Tool.JobToolName.Render("Job"),
		sty.Tool.JobAction.Render("("+action+")"),
		sty.Tool.JobID.Render(jobIDLabel(jobID)),
		sty.Tool.JobID.Render(oneLineSpace.Replace(detail)),
	)
	available := width - lipgloss.Width(prefix) - 1
	if description == "" || available < 10 {
		return ansi.Truncate(prefix, width, "…")
	}
	return prefix + " " + sty.Tool.JobDescription.Render(ansi.Truncate(oneLineSpace.Replace(description), available, "…"))
}
