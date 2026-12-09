package model

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

var chiefWindowCommands = []commands.CustomCommand{
	{ID: "user:build", Name: "build", Content: "Build $ARGUMENTS.", Skills: []string{"jq"}, Location: "/cmds/build/COMMAND.md"},
	{ID: "user:today", Name: "today", Content: "Plan the day.", UserOnly: true},
	{ID: "user:shutdown", Name: "shutdown", Content: "End the day.", UserOnly: true},
	{ID: "user:wrap", Name: "wrap", Content: "Wrap.", UserOnly: true},
	{ID: "user:sitrep", Name: "sitrep", Content: "Report.", ChiefFollow: true, Location: "/cmds/sitrep/COMMAND.md"},
	{ID: "user:fix", Name: "fix", Content: "Fix $TARGET.", Arguments: []commands.Argument{{ID: "TARGET", Title: "TARGET", Required: true}}},
}

// newChiefCommandFixture is a UI in the chief's window, with the chief
// window's commands and a skill chip's skill active.
func newChiefCommandFixture(t *testing.T) *uiFixture {
	t.Helper()
	f := newUIFixture(t)
	f.ws.chief = "sess-1"
	f.ws.active = map[string]*skills.Skill{
		"jq":       {Name: "jq", Instructions: "Use jq."},
		"go-style": {Name: "go-style", Instructions: "Write Go well.", Source: "user"},
	}
	f.u.customCommands = append(f.u.customCommands, chiefWindowCommands...)
	return f
}

func TestTheChiefWindowSendsACommandRequest(t *testing.T) {
	t.Parallel()
	f := newChiefCommandFixture(t)
	f.u.attachments.Update(attachments.SkillAttachment{Name: "go-style", Instructions: "Write Go well."})

	infos := f.submit("/build plans/x.md")

	require.Empty(t, infos)
	require.Equal(t, []string{`<command_request name="build" skills="go-style">plans/x.md</command_request>`}, f.ws.runs)
	require.Equal(t, "/build plans/x.md", f.ws.inputs[0].Text)
	require.Equal(t, []string{"go-style"}, f.ws.inputs[0].Skills)
}

func TestTheChiefWindowRefusesSomeCommandsLocally(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		line       string
		want       string
		wantEditor string
	}{
		"today":    {line: "/today", want: "This runs in an ordinary Anvil window, not the chief's"},
		"shutdown": {line: "/shutdown", want: "This runs in an ordinary Anvil window, not the chief's"},
		"wrap":     {line: "/wrap", want: "The chief session isn't wrapped; close its leads instead"},
		"named arguments": {
			line: "/fix the loop", wantEditor: "/fix the loop",
			want: "/fix has named arguments, which the chief can't pass to a lead; run it in an ordinary Anvil window",
		},
		"closing tag in the arguments": {
			line: "/build a </command_request> b", wantEditor: "/build a </command_request> b",
			want: "Arguments for the chief can't contain </command_request",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newChiefCommandFixture(t)

			infos := f.submit(tt.line)

			require.Equal(t, []util.InfoMsg{{Type: util.InfoTypeInfo, Msg: tt.want}}, infos)
			require.Empty(t, f.ws.runs, "nothing is sent to the chief")
			require.False(t, f.u.dialog.ContainsDialog(dialog.ArgumentsID))
			require.Equal(t, tt.wantEditor, f.u.textarea.Value())
		})
	}
}

func TestTheChiefWindowSendsAChiefFollowCommandExpanded(t *testing.T) {
	t.Parallel()
	f := newChiefCommandFixture(t)

	f.submit("/sitrep")

	want := commands.Expand(chiefWindowCommands[4], "", nil, f.ws.ActiveSkillByName).Message()
	require.Equal(t, []string{want}, f.ws.runs)
}

func TestTheChiefWindowsPaletteSendsACommandRequest(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		action    dialog.ActionRunCustomCommand
		wantRun   string
		wantInfos []util.InfoMsg
	}{
		"with arguments": {
			action:  dialog.ActionRunCustomCommand{Name: "build", Content: "Build $ARGUMENTS.", Args: map[string]string{rawArgumentsID: "plans/x.md"}},
			wantRun: `<command_request name="build">plans/x.md</command_request>`,
		},
		"user only": {
			action:    dialog.ActionRunCustomCommand{Name: "today", Content: "Plan the day."},
			wantInfos: []util.InfoMsg{{Type: util.InfoTypeInfo, Msg: "This runs in an ordinary Anvil window, not the chief's"}},
		},
		"named arguments": {
			action:    dialog.ActionRunCustomCommand{Name: "fix", Content: "Fix $TARGET.", Arguments: chiefWindowCommands[5].Arguments},
			wantInfos: []util.InfoMsg{{Type: util.InfoTypeInfo, Msg: "/fix has named arguments, which the chief can't pass to a lead; run it in an ordinary Anvil window"}},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newChiefCommandFixture(t)

			infos := f.dialogAction(tt.action)

			require.Equal(t, tt.wantInfos, infos)
			require.False(t, f.u.dialog.ContainsDialog(dialog.ArgumentsID))
			if tt.wantRun == "" {
				require.Empty(t, f.ws.runs)
				return
			}
			require.Equal(t, []string{tt.wantRun}, f.ws.runs)
			require.Equal(t, "/build plans/x.md", f.ws.inputs[0].Text)
		})
	}
}

func TestACommandRequestRestoresAsTyped(t *testing.T) {
	t.Parallel()
	f := newChiefCommandFixture(t)
	msg := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{
		Text: `<command_request name="build" skills="go-style,gone">plans/x.md</command_request>`,
	}}}

	state := composerFromMessage(msg, f.ws.ActiveSkillByName, f.u.customCommands)

	require.Equal(t, "/build plans/x.md", state.text)
	require.Equal(t, []attachments.SkillAttachment{
		{Name: "go-style", Instructions: "Write Go well.", Source: "user"},
		{Name: "gone"},
	}, state.skills)
}

func TestTheChatShowsACommandRequestAsTyped(t *testing.T) {
	t.Parallel()
	f := newChiefCommandFixture(t)
	msg := &message.Message{ID: "m1", Role: message.User, Parts: []message.ContentPart{message.TextContent{
		Text: `<command_request name="build" skills="go-style">plans/x.md</command_request>`,
	}}}

	item := chat.NewUserMessageItem(f.u.com.Styles, msg, nil)

	require.Equal(t, "/build plans/x.md", item.(interface{ SelectionSource() string }).SelectionSource())
}

func TestOnlyTheChiefWindowSendsACommandRequest(t *testing.T) {
	t.Parallel()
	request := `<command_request name="build">plans/x.md</command_request>`
	tests := map[string]struct {
		chief     string
		noSession bool
		want      string
	}{
		"an ordinary window":             {want: "Build plans/x.md."},
		"a new ordinary window":          {noSession: true, want: "Build plans/x.md."},
		"another session than the chief": {chief: "sess-chief", want: "Build plans/x.md."},
		"the chief window":               {chief: "sess-1", want: request},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newChiefCommandFixture(t)
			f.ws.chief = tt.chief
			if tt.noSession {
				f.u.session = nil
			}

			infos := f.submit("/build plans/x.md")

			require.Empty(t, infos)
			require.Len(t, f.ws.runs, 1)
			require.Contains(t, f.ws.runs[0], tt.want)
		})
	}
}

func TestThePaletteUsesTheFirstLoadedCommand(t *testing.T) {
	t.Parallel()
	f := newChiefCommandFixture(t)
	f.u.customCommands = []commands.CustomCommand{chiefWindowCommands[1]}

	infos := f.dialogAction(dialog.ActionRunCustomCommand{Name: "today", Content: "Plan the day."})

	require.Equal(t, []util.InfoMsg{{Type: util.InfoTypeInfo, Msg: "This runs in an ordinary Anvil window, not the chief's"}}, infos)
	require.Empty(t, f.ws.runs)
}

func TestTheChiefWindowHidesTheBuiltinsItRefuses(t *testing.T) {
	t.Parallel()
	f := newChiefCommandFixture(t)

	var names []string
	for _, item := range f.u.buildSlashACItems() {
		names = append(names, item.Name)
	}
	require.NotContains(t, names, "new")
	require.NotContains(t, names, "sessions")
	require.Contains(t, names, "tree")
}

func TestTheBuiltinsAreTheOnesTheChiefKnows(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)

	var names []string
	for _, b := range f.u.builtinCommands() {
		names = append(names, b.name)
	}
	require.ElementsMatch(t, commands.BuiltinNames, names, "the chief refuses a lead on any built-in")
	require.Subset(t, commands.BuiltinNames, chiefRefusedBuiltins)
}

func TestTheChiefWindowsHelpLeavesOutTheSessionKeysItRefuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief string
		want  bool
	}{
		"chief window":    {chief: "sess-1"},
		"ordinary window": {want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUIFixture(t)
			f.ws.chief = tc.chief
			f.u.state = uiChat

			var keys []string
			for _, col := range f.u.FullHelp() {
				for _, b := range col {
					keys = append(keys, b.Help().Key)
				}
			}
			require.Equal(t, tc.want, slices.Contains(keys, "ctrl+n"))
			require.Equal(t, tc.want, slices.Contains(keys, "ctrl+s"))
			require.Contains(t, keys, "ctrl+l", "the rest stay")
		})
	}
}
