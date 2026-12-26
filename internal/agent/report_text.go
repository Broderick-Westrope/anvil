package agent

import (
	"regexp"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/jobevents"
)

// The openings of the sections response appends to the subagent's output,
// each after a blank line.
const (
	recoveredPrefix       = "recovered after "
	injectedHeader        = "Injected during this run:"
	unreadFollowUpsHeader = "Follow-ups the subagent never read (it reads them when resumed):"
	handleLine            = "\n\nsubagent_id: "
)

// appendedSections are the openings of the sections response may append
// between the recovery line and the handle line, last appended first.
var appendedSections = []string{
	"\n\n" + unreadFollowUpsHeader,
	"\n\n" + injectedHeader,
	"\n\n" + killedWithClose,
	"\n\n" + jobevents.JobsBlockOpen,
}

// recoverySection matches taskCall.recoveryLine, the first section
// response appends, at the end of what's left once every later one is cut.
var recoverySection = regexp.MustCompile(`\n\n` + recoveredPrefix + `\d+ transient failures?: [^\n]*$`)

// ReportText is the subagent's own report in a background call's stored
// result: its notice's body less the sections Anvil appended, which may
// quote steers, follow-ups and jobs the subagent didn't write. Each is cut
// at its last opening, last appended first, so a report that quotes one
// earlier on keeps what follows the quote.
func ReportText(result string) string {
	body := jobevents.SubagentResultBody(result)
	if i := strings.LastIndex(body, handleLine); i >= 0 {
		body = body[:i]
	}
	for _, opening := range appendedSections {
		if i := strings.LastIndex(body, opening); i >= 0 {
			body = body[:i]
		}
	}
	if loc := recoverySection.FindStringIndex(body); loc != nil {
		body = body[:loc[0]]
	}
	return body
}
