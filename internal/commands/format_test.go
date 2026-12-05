package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFormatExpansionXML(t *testing.T) {
	t.Parallel()

	got := FormatExpansionXML("/review fix typo", "", "Review the following:\nfix typo")
	want := "<command_expansion command=\"/review fix typo\">\nReview the following:\nfix typo\n</command_expansion>"
	require.Equal(t, want, got)
}

func TestFormatExpansionXML_EscapesQuotes(t *testing.T) {
	t.Parallel()

	got := FormatExpansionXML(`/review scope="auth"`, "", "content")
	require.Contains(t, got, `command="/review scope=&quot;auth&quot;"`)
}

func TestCollapseExpansionXML(t *testing.T) {
	t.Parallel()

	wrapped := FormatExpansionXML("/review fix typo", "", "Review the following:\nfix typo")
	require.Equal(t, "/review fix typo", CollapseExpansionXML(wrapped))
}

func TestCollapseExpansionXML_RoundTripsQuotes(t *testing.T) {
	t.Parallel()

	line := `/review scope="auth"`
	wrapped := FormatExpansionXML(line, "", "content")
	require.Equal(t, line, CollapseExpansionXML(wrapped))
}

func TestCollapseExpansionXML_RoundTripsAmpersandEntities(t *testing.T) {
	t.Parallel()

	line := `/review find &quot;this&quot; & that`
	wrapped := FormatExpansionXML(line, "", "content")
	require.Equal(t, line, CollapseExpansionXML(wrapped))
}

func TestCollapseExpansionXML_EmptyContent(t *testing.T) {
	t.Parallel()

	wrapped := FormatExpansionXML("/cmd", "", "")
	require.Equal(t, "/cmd", CollapseExpansionXML(wrapped))
}

func TestCollapseExpansionXML_MultipleBlocks(t *testing.T) {
	t.Parallel()

	text := FormatExpansionXML("/one", "", "first") + "\n\n" + FormatExpansionXML("/two", "", "second")
	require.Equal(t, "/one\n\n/two", CollapseExpansionXML(text))
}

// Documents a known limitation shared with the skill_content pattern: the
// non-greedy regex closes at the first "\n</command_expansion>" inside the
// content, leaving the real closing tag visible. Update this test if the
// matching strategy is ever made structural.
func TestCollapseExpansionXML_ContentContainsClosingTag(t *testing.T) {
	t.Parallel()

	wrapped := FormatExpansionXML("/cmd", "", "before\n</command_expansion>\nafter")
	require.Equal(t, "/cmd\nafter\n</command_expansion>", CollapseExpansionXML(wrapped))
}

func TestCollapseExpansionXML_PreservesSurroundingText(t *testing.T) {
	t.Parallel()

	text := "before\n\n" + FormatExpansionXML("/cmd", "", "expanded") + "\n\nafter"
	require.Equal(t, "before\n\n/cmd\n\nafter", CollapseExpansionXML(text))
}

func TestCollapseExpansionXML_NoBlock(t *testing.T) {
	t.Parallel()

	require.Equal(t, "plain message", CollapseExpansionXML("plain message"))
}

func TestFormatExpansionXML_RecordsLocation(t *testing.T) {
	t.Parallel()

	got := FormatExpansionXML("/wtp-pruning", `/cmds/a "b"/COMMAND.md`, "body")
	want := "<command_expansion command=\"/wtp-pruning\" location=\"/cmds/a &quot;b&quot;/COMMAND.md\">\nbody\n</command_expansion>"
	require.Equal(t, want, got)
}

func TestCollapseExpansionXML_WithLocation(t *testing.T) {
	t.Parallel()

	wrapped := FormatExpansionXML("/wtp-pruning eucalyptusvc", "/cmds/wtp-pruning/COMMAND.md", "body")
	require.Equal(t, "/wtp-pruning eucalyptusvc", CollapseExpansionXML(wrapped))
}

func TestParseWorkflowTurnXML(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		text        string
		wantCommand string
		wantBody    string
		wantOK      bool
	}{
		"a whole element": {
			text:        "<workflow_turn command=\"/build\">\nBuild it.\nCarefully.\n</workflow_turn>",
			wantCommand: "/build",
			wantBody:    "Build it.\nCarefully.",
			wantOK:      true,
		},
		"escaped command": {
			text:        "<workflow_turn command=\"/a&quot;b&amp;c\">\nx\n</workflow_turn>",
			wantCommand: `/a"b&c`,
			wantBody:    "x",
			wantOK:      true,
		},
		"plain user text": {text: "hello"},
		"text around the element": {
			text: "before <workflow_turn command=\"/build\">\nx\n</workflow_turn>",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			command, body, ok := ParseWorkflowTurnXML(tc.text)
			require.Equal(t, tc.wantOK, ok)
			require.Equal(t, tc.wantCommand, command)
			require.Equal(t, tc.wantBody, body)
		})
	}
}
