package apiserver_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

func TestSkillListIncludesBuiltinSkills(t *testing.T) {
	h := start(t, true)

	var list api.SkillList
	_, err := h.client("agent").Call(t.Context(), "skill.list", nil, &list)
	require.NoError(t, err)

	require.Len(t, list.States, len(h.f.Workspace.Skills().States))
	var jq *api.SkillSummary
	for i := range list.Builtin {
		if list.Builtin[i].Name == "jq" {
			jq = &list.Builtin[i]
		}
	}
	require.NotNil(t, jq)
	require.NotEmpty(t, jq.Description)
}

func TestSkillListCarriesTheActiveSkillsWithTheirInstructions(t *testing.T) {
	h := start(t, true)

	var list api.SkillList
	_, err := h.client("agent").Call(t.Context(), "skill.list", nil, &list)
	require.NoError(t, err)

	want := h.f.Workspace.Skills().Active
	require.Contains(t, want, h.f.Workspace.ActiveSkillByName("jq"))
	require.Len(t, list.Active, len(want))
	for i, a := range want {
		require.Equal(t, a.Name, list.Active[i].Name)
		require.Equal(t, a.Description, list.Active[i].Description)
		require.Equal(t, a.Instructions, list.Active[i].Instructions)
	}
}

func TestSkillGetReturnsInstructions(t *testing.T) {
	h := start(t, true)

	var skill api.Skill
	_, err := h.client("agent").Call(t.Context(), "skill.get", map[string]any{"name": "jq"}, &skill)
	require.NoError(t, err)

	require.Equal(t, "jq", skill.Name)
	require.Equal(t, h.f.Workspace.ActiveSkillByName("jq").Instructions, skill.Instructions)
	_, err = h.client("agent").Call(t.Context(), "skill.get", map[string]any{"name": "nope"}, &skill)
	requireReason(t, err, api.ReasonNotFound)
}

func TestCommandListReadsTheServersCommands(t *testing.T) {
	h := start(t, true)
	dir := filepath.Join(h.f.Config.Config().Options.ProjectDirectory, "commands", "ship")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "COMMAND.md"), []byte("---\ndescription: Ship it\nskills: [jq]\n---\nShip $ARGUMENTS\n"), 0o644))

	var cmds []api.Command
	_, err := h.client("agent").Call(t.Context(), "command.list", nil, &cmds)
	require.NoError(t, err)

	require.Len(t, cmds, 1)
	require.Equal(t, api.CommandCustom, cmds[0].Kind)
	require.Equal(t, "Ship it", cmds[0].Description)
	require.Equal(t, "project", cmds[0].Source)
	require.Equal(t, []string{"jq"}, cmds[0].Skills)
	require.Contains(t, cmds[0].Content, "Ship $ARGUMENTS")
	require.Equal(t, filepath.Join(dir, "COMMAND.md"), cmds[0].Location)
}

func TestAttachedSkills(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)

	states := w.Skills().States
	jq := w.ActiveSkillByName("jq")

	want := h.f.Workspace.Skills().States
	require.Len(t, states, len(want))
	for i := range want {
		require.Equal(t, want[i].Name, states[i].Name)
		require.Equal(t, want[i].State, states[i].State)
	}
	require.NotNil(t, jq)
	require.Equal(t, h.f.Workspace.ActiveSkillByName("jq").Instructions, jq.Instructions)
	require.Nil(t, w.ActiveSkillByName("nope"))
}

func TestConfigReloadPublishesCommands(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	events := stream(t, c, []string{api.ScopeProject}, "")
	dir := filepath.Join(h.f.Config.Config().Options.ProjectDirectory, "commands", "ship")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "COMMAND.md"), []byte("---\ndescription: Ship it\n---\nShip\n"), 0o644))

	_, err := c.Call(t.Context(), "config.reload", nil, nil)
	require.NoError(t, err)

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventCommandsChanged })
	ev := got[len(got)-1]
	require.Equal(t, "commands", ev.Key)
	var cmds []api.Command
	require.NoError(t, json.Unmarshal(ev.Data, &cmds))
	require.Len(t, cmds, 1)
	require.Equal(t, "Ship it", cmds[0].Description)
}

func TestTheProjectSnapshotCarriesCommands(t *testing.T) {
	h := start(t, false)
	dir := filepath.Join(h.f.Config.Config().Options.ProjectDirectory, "commands", "ship")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "COMMAND.md"), []byte("---\ndescription: Ship it\n---\nShip\n"), 0o644))

	events := stream(t, h.client("gui"), []string{api.ScopeProject}, "")
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })

	var snap api.Snapshot
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &snap))
	require.NotEmpty(t, snap.Scopes[api.ScopeProject].Commands)
}
