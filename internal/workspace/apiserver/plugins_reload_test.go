package apiserver_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/stretchr/testify/require"
)

func serveWithoutCoordinator(t *testing.T) *harness {
	t.Helper()
	f := branchfixture.New(t)
	f.Workspace.App().AgentCoordinator = nil
	return serve(t, f)
}

// reloadPublishedCommands reloads config and reports whether the reload
// published the command list.
func reloadPublishedCommands(t *testing.T, h *harness) (api.ReloadReport, bool) {
	t.Helper()
	dir := filepath.Join(h.f.Config.Config().Options.ProjectDirectory, "commands", "ship")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "COMMAND.md"), []byte("---\ndescription: Ship it\n---\nShip\n"), 0o644))
	c := h.client("tui")
	events := stream(t, c, []string{api.ScopeProject}, "")
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })

	var report api.ReloadReport
	_, err := c.Call(t.Context(), "config.reload", nil, &report)
	require.NoError(t, err)
	_, err = c.Call(t.Context(), "config.set", map[string]any{"scope": "global", "key": "options.disable_notifications", "value": true}, nil)
	require.NoError(t, err)

	configs := 0
	got := until(t, events, func(ev api.Event) bool {
		if ev.Type == api.EventConfigChanged {
			configs++
		}
		return configs == 2
	})
	for _, ev := range got {
		if ev.Type == api.EventCommandsChanged {
			return report, true
		}
	}
	return report, false
}

func TestAReloadWithoutACoordinatorSkipsPluginsAndCommands(t *testing.T) {
	h := serveWithoutCoordinator(t)

	report, published := reloadPublishedCommands(t, h)

	require.True(t, report.PluginsSkipped)
	require.False(t, published)
}

func TestAReloadThatCantPauseTheAgentLeavesCommandsAlone(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.f.Provider.Enqueue(branchfixture.Response{Text: "busy", Started: started, Release: release})
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hold"}, nil)
	require.NoError(t, err)
	<-started

	report, published := reloadPublishedCommands(t, h)

	require.True(t, report.PluginsBusy)
	require.False(t, published)
}

func TestSkillListWithoutACoordinatorListsTheLatestDiscovered(t *testing.T) {
	h := serveWithoutCoordinator(t)
	latest := skills.GetLatestStates()
	require.NotEmpty(t, latest, "the fixture's coordinator discovered skills")

	var list api.SkillList
	_, err := h.client("tui").Call(t.Context(), "skill.list", nil, &list)
	require.NoError(t, err)

	require.Len(t, list.States, len(latest))
}
