package agent

import (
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

var appendedSections = []string{
	"\n\n" + recoveredPrefix,
	"\n\n" + jobevents.JobsBlockOpen,
	"\n\n" + killedWithClose,
	"\n\n" + injectedHeader,
	"\n\n" + unreadFollowUpsHeader,
	handleLine,
}

// ReportText is the subagent's own report in a background call's stored
// result: its notice's body up to the first section Anvil appended, which
// may quote steers, follow-ups and jobs the subagent didn't write.
func ReportText(result string) string {
	body := jobevents.SubagentResultBody(result)
	end := len(body)
	for _, opening := range appendedSections {
		if i := strings.Index(body, opening); i >= 0 {
			end = min(end, i)
		}
	}
	return body[:end]
}
