package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/ui/autocomplete"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	uistyles "github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

// The sidebar lists the workspace's discovered skills and its builtin
// skills, which may not have a state yet, both read through the workspace.
func TestSkillStatusItemsListTheWorkspacesSkillsAndBuiltins(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.ws.skillStates = []*skills.SkillState{
		{Name: "go-doc", Path: "/tmp/go-doc/SKILL.md", State: skills.StateNormal},
		{Name: "broken", Path: "/tmp/broken/SKILL.md", State: skills.StateError},
	}
	f.ws.builtin = []*skills.Skill{{Name: "jq"}, {Name: "go-doc"}}
	f.run(f.u.loadSkills)

	st := f.u.com.Styles
	var got []skillStatusItem
	for _, item := range f.u.skillStatusItems() {
		got = append(got, skillStatusItem{icon: item.icon, name: item.name})
	}
	require.Equal(t, []skillStatusItem{
		{icon: st.Resource.ErrorIcon.String(), name: "broken"},
		{icon: st.Resource.OnlineIcon.String(), name: "go-doc"},
		{icon: st.Resource.OnlineIcon.String(), name: "jq"},
	}, got)
}

func TestSkillStatusItemsExcludesDisabledSkills(t *testing.T) {
	t.Parallel()

	st := uistyles.TokyoNight()
	ui := &UI{
		com: &common.Common{
			Styles:    &st,
			Workspace: &testWorkspace{cfg: &config.Config{Options: &config.Options{DisabledSkills: []string{"go-doc", "anvil-config"}}}},
		},
		skillStates: []*skills.SkillState{
			{Name: "go-doc", Path: "/tmp/go-doc/SKILL.md", State: skills.StateNormal},
		},
	}

	items := ui.skillStatusItems()

	for _, item := range items {
		require.NotEqual(t, "go-doc", item.name)
		require.NotEqual(t, "anvil-config", item.name)
	}
}

// skillLookupCounter counts ActiveSkillByName calls, each a call to the
// server in attach mode.
type skillLookupCounter struct {
	*uiTestWorkspace
	lookups int
}

func (w *skillLookupCounter) ActiveSkillByName(name string) *skills.Skill {
	w.lookups++
	return w.uiTestWorkspace.ActiveSkillByName(name)
}

// Update builds the slash menu and skill picker from the skills it loaded,
// never by asking the workspace for one skill at a time.
func TestSkillItemsComeFromTheLoadedSkillsWithoutPerSkillLookups(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.ws.skillStates = []*skills.SkillState{
		{Name: "listed", State: skills.StateNormal},
		{Name: "broken", State: skills.StateError},
		{Name: "inactive", State: skills.StateNormal},
	}
	f.ws.active = map[string]*skills.Skill{"listed": {Name: "listed", Description: "listed desc"}}
	counter := &skillLookupCounter{uiTestWorkspace: f.ws}
	f.u.com.Workspace = counter

	f.run(f.u.loadSkills)
	f.u.openSkillPickerDialog()
	picker, ok := f.u.dialog.Dialog(dialog.SkillPickerID).(*dialog.SkillPicker)
	require.True(t, ok)
	require.Equal(t, dialog.ActionAttachSkill{Name: "listed"}, picker.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}),
		"the picker lists the active skill, not the inactive one")
	f.ws.active["fresh"] = &skills.Skill{Name: "fresh", Description: "fresh desc", Unlisted: true}
	f.ws.skillStates = []*skills.SkillState{
		{Name: "listed", State: skills.StateNormal},
		{Name: "fresh", State: skills.StateNormal},
	}
	_, cmd := f.u.Update(pubsub.Event[skills.Event]{Payload: skills.Event{States: f.ws.skillStates}})
	f.run(cmd)

	got := map[string]autocomplete.Item{}
	for _, item := range f.u.buildSlashACItems() {
		if item.Type == autocomplete.SkillItem {
			got[item.Name] = item
		}
	}
	require.Equal(t, map[string]autocomplete.Item{
		"listed": {Name: "listed", Description: "listed desc", Type: autocomplete.SkillItem, ID: "skill:listed"},
		"fresh":  {Name: "fresh", Description: "fresh desc", Type: autocomplete.SkillItem, Unlisted: true, ID: "skill:fresh"},
	}, got, "a skills event's new skill gets its description once the active skills are read again")
	require.True(t, f.u.dialog.ContainsDialog(dialog.SkillPickerID))
	require.Zero(t, counter.lookups)
}
