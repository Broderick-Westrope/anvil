package commands_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/stretchr/testify/require"
)

func TestExpand(t *testing.T) {
	t.Parallel()

	active := map[string]*skills.Skill{
		"go-style": {Name: "go-style", Instructions: "Write Go well."},
		"tdd":      {Name: "tdd", Instructions: "Test first."},
	}
	lookup := func(name string) *skills.Skill { return active[name] }
	build := commands.CustomCommand{
		Name: "build", DisplayName: "ce:build", Content: "Build $ARGUMENTS.",
		Skills: []string{"go-style", "missing"}, Location: "/cmds/build/COMMAND.md",
	}
	fix := commands.CustomCommand{
		Name: "fix", Content: "Fix $ARGUMENTS in $TARGET.",
		Arguments: []commands.Argument{{ID: "TARGET"}},
	}

	tests := map[string]struct {
		cmd   commands.CustomCommand
		raw   string
		named map[string]string
		want  commands.Expansion
	}{
		"skills and arguments": {
			cmd: build, raw: "plans/x.md",
			want: commands.Expansion{
				Skills:  "<skill_content name=\"go-style\">\nWrite Go well.\n</skill_content>",
				Content: "Build plans/x.md.",
				XML:     "<command_expansion command=\"/ce:build plans/x.md\" location=\"/cmds/build/COMMAND.md\">\nBuild plans/x.md.\n</command_expansion>",
			},
		},
		"named arguments in the line": {
			cmd: fix, raw: " the loop ", named: map[string]string{"TARGET": "auth"},
			want: commands.Expansion{
				Content: "Fix  the loop  in auth.",
				XML:     "<command_expansion command=\"/fix the loop TARGET=&quot;auth&quot;\">\nFix  the loop  in auth.\n</command_expansion>",
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, commands.Expand(tc.cmd, tc.raw, tc.named, lookup))
		})
	}
}

func TestExpansionMessage(t *testing.T) {
	t.Parallel()

	require.Equal(t, "S\n\nX", commands.Expansion{Skills: "S", XML: "X"}.Message())
	require.Equal(t, "X", commands.Expansion{XML: "X"}.Message())
}

func TestCommandRequestXMLRoundTrip(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		name       string
		skills     []string
		args       string
		wantXML    string
		wantLine   string
		wantSkills []string
	}{
		"arguments and skills": {
			name: "build", skills: []string{"go-style", "tdd"}, args: "plans/x.md",
			wantXML:  `<command_request name="build" skills="go-style,tdd">plans/x.md</command_request>`,
			wantLine: "/build plans/x.md", wantSkills: []string{"go-style", "tdd"},
		},
		"bare": {
			name:     "grill",
			wantXML:  `<command_request name="grill"></command_request>`,
			wantLine: "/grill",
		},
		"arguments copied as typed": {
			name: "ce:build", args: "say \"hi\" & <b>\nthen stop",
			wantXML:  "<command_request name=\"ce:build\">say \"hi\" & <b>\nthen stop</command_request>",
			wantLine: "/ce:build say \"hi\" & <b>\nthen stop",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			xml := commands.FormatCommandRequestXML(tc.name, tc.skills, tc.args)
			require.Equal(t, tc.wantXML, xml)
			line, skills := commands.CollapseCommandRequestXML(xml)
			require.Equal(t, tc.wantLine, line)
			require.Equal(t, tc.wantSkills, skills)
		})
	}
}

func TestCollapseCommandRequestXMLLeavesOtherTextAlone(t *testing.T) {
	t.Parallel()

	line, skills := commands.CollapseCommandRequestXML("just a prompt")
	require.Equal(t, "just a prompt", line)
	require.Nil(t, skills)
}
