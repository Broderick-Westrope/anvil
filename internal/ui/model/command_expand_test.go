package model

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
)

// The TUI sends what commands.Expand gives, which the chief's task tool
// also starts leads on, from the slash line and the palette alike.
func TestTheTUISendsTheSharedExpansion(t *testing.T) {
	t.Parallel()

	build := commands.CustomCommand{
		ID: "user:build", Name: "build", Content: "Build $ARGUMENTS.",
		Skills: []string{"go-style"}, Location: "/cmds/build/COMMAND.md",
	}
	active := map[string]*skills.Skill{"go-style": {Name: "go-style", Instructions: "Write Go well."}}
	want := commands.Expand(build, "plans/x.md", nil, func(name string) *skills.Skill { return active[name] }).Message()

	tests := map[string]func(f *uiFixture){
		"slash": func(f *uiFixture) { f.submit("/build plans/x.md") },
		"palette": func(f *uiFixture) {
			f.dialogAction(dialog.ActionRunCustomCommand{
				Name: "build", Content: build.Content, Skills: build.Skills, Location: build.Location,
				Args: map[string]string{rawArgumentsID: "plans/x.md"},
			})
		},
	}
	for name, run := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUIFixture(t)
			f.ws.active = active
			f.u.customCommands = append(f.u.customCommands, build)
			run(f)
			require.Equal(t, []string{want}, f.ws.runs)
		})
	}
}
