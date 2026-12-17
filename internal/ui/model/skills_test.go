package model

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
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
