package agent

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestReportTextIsTheSubagentsOwnReport(t *testing.T) {
	t.Parallel()
	const report = "Opened https://github.com/tally/ferry/pull/7.\n\nTests pass."
	tests := map[string]struct {
		call      taskCall
		err       error
		handedOff string
		want      string
	}{
		"every section appended": {
			call: taskCall{
				handle: "lead-ferry", output: report, recoveries: []string{"503 overloaded"},
				unreadFollowUps: []string{"also see https://github.com/tally/ferry/pull/9"},
				lease: &subagentLease{delivered: []message.InjectionContent{
					{Kind: message.InjectionKindSteer, Text: "review https://github.com/tally/ferry/pull/8 too"},
					{Kind: message.InjectionKindFollowUp, Text: "and https://github.com/tally/ferry/pull/10"},
				}},
			},
			handedOff: jobsBlock([]string{"job-1 go test (running, 1m)"}, nil, ""),
			want:      report,
		},
		"the handle only": {
			call: taskCall{handle: "lead-ferry", output: report, lease: &subagentLease{}},
			want: report,
		},
		"jobs killed with a close": {
			call:      taskCall{handle: "lead-ferry", output: report, lease: &subagentLease{}},
			handedOff: killedWithClose + "job-1 (exited).",
			want:      report,
		},
		"a report quoting a handle line before its PR": {
			call: taskCall{
				handle: "lead-ferry", output: "Resumed the old lead:\n\nsubagent_id: lead-tally\n\nThen opened https://github.com/tally/ferry/pull/7.",
				lease: &subagentLease{},
			},
			want: "Resumed the old lead:\n\nsubagent_id: lead-tally\n\nThen opened https://github.com/tally/ferry/pull/7.",
		},
		"a report with a paragraph opening like the recovery line": {
			call: taskCall{
				handle: "lead-ferry", output: "Tests failed twice.\n\nrecovered after a rebase, opened https://github.com/tally/ferry/pull/7.",
				recoveries: []string{"503 overloaded"}, lease: &subagentLease{},
			},
			want: "Tests failed twice.\n\nrecovered after a rebase, opened https://github.com/tally/ferry/pull/7.",
		},
		"a failed run": {
			call: taskCall{handle: "lead-ferry", lease: &subagentLease{}},
			err:  errSubAgentRun{msg: "provider error"},
			want: "provider error",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp, err := tc.call.response(tc.err, tc.handedOff)
			require.NoError(t, err)
			require.NotEqual(t, tc.want, resp.Content, "the response carries more than the report")
			stored := childNotice(tc.call.handle, "lead", "Fix ferry", session.SubagentCallCompleted, resp.Content) +
				"\n\n  " + closeOutcome(tc.call.handle, session.SubagentCallCompleted, true, nil)

			require.Equal(t, tc.want, ReportText(stored))
		})
	}
}

func TestReportTextOfTextThatIsNoNotice(t *testing.T) {
	t.Parallel()
	require.Equal(t, "Done.", ReportText("Done.\n\nsubagent_id: lead-ferry"))
	require.Equal(t, "Done.", ReportText("Done."))
	require.Empty(t, ReportText("\n\nsubagent_id: lead-ferry"), "a section can open the text")
	require.Empty(t, ReportText("\n\n"+injectedHeader+"\n- steer"), "an appended section can open the text")
	require.Empty(t, ReportText(""))
	require.Equal(t, "Done.\n\nrecovered after 2 transient failures: a, b\n\nthen https://github.com/tally/ferry/pull/7",
		ReportText("Done.\n\nrecovered after 2 transient failures: a, b\n\nthen https://github.com/tally/ferry/pull/7"), "a recovery line comes before every other section")
}
