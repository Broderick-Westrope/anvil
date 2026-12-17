package workspace_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

// The active skills are the coordinator's, in state order: a skill that
// failed to load or is disabled has a state but isn't active.
func TestSkillsListTheActiveSkillsAmongTheStates(t *testing.T) {
	f := branchfixture.New(t)
	dir := t.TempDir()
	write := func(name, content string) {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte(content), 0o644))
	}
	write("a-broken", "no frontmatter\n")
	write("b-good", "---\nname: b-good\ndescription: A good skill\n---\nDo good\n")
	opts := f.Config.Config().Options
	opts.SkillsPaths = []string{dir}
	opts.DisabledSkills = []string{"jq"}
	_, err := f.Workspace.App().AgentCoordinator.ReloadPlugins(f.Context)
	require.NoError(t, err)

	c := f.Workspace.Skills()

	var wantActive, gotActive []string
	var broken, disabled bool
	for _, ss := range c.States {
		broken = broken || ss.State == skills.StateError
		disabled = disabled || ss.Name == "jq"
		if ss.State == skills.StateNormal && ss.Name != "jq" {
			wantActive = append(wantActive, ss.Name)
		}
	}
	for _, a := range c.Active {
		gotActive = append(gotActive, a.Name)
	}
	require.True(t, broken, "the broken skill has an error state")
	require.True(t, disabled, "the disabled skill has a state")
	require.Contains(t, gotActive, "b-good")
	require.Equal(t, wantActive, gotActive)
	require.NotEmpty(t, c.Builtin)
}
