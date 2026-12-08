package dialog

import (
	"slices"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

// bouncerCommandsWorkspace is a minimal [workspace.Workspace] stub for
// exercising the "cycle_bouncer" command palette item.
type bouncerCommandsWorkspace struct {
	workspace.Workspace
	cfg        *config.Config
	configured bool
	mode       permission.BouncerMode
}

func (w *bouncerCommandsWorkspace) Config() *config.Config { return w.cfg }

func (w *bouncerCommandsWorkspace) PermissionBouncerConfigured() bool { return w.configured }

func (w *bouncerCommandsWorkspace) PermissionBouncerMode() permission.BouncerMode {
	return w.mode
}

func testCommandsConfig() *config.Config {
	return &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}
}

func findCommandItem(items []*CommandItem, id string) *CommandItem {
	for _, item := range items {
		if item.ID() == id {
			return item
		}
	}
	return nil
}

func TestDefaultCommands_CycleBouncerAbsentWhenNotConfigured(t *testing.T) {
	t.Parallel()

	s := styles.TokyoNight()
	com := &common.Common{
		Styles:    &s,
		Workspace: &bouncerCommandsWorkspace{cfg: testCommandsConfig(), configured: false},
	}
	c := &Commands{com: com}

	require.Nil(t, findCommandItem(c.defaultCommands(), "cycle_bouncer"))
}

func TestDefaultCommands_CycleBouncerPresentWhenConfigured(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		mode          permission.BouncerMode
		wantLabelHas  []string
		wantLabelMiss []string
	}{
		{
			name:         "off cycles to shadow",
			mode:         permission.BouncerOff,
			wantLabelHas: []string{"Off", "Shadow"},
		},
		{
			name:         "shadow cycles to enforce",
			mode:         permission.BouncerShadow,
			wantLabelHas: []string{"Shadow", "Enforce"},
		},
		{
			name:         "enforce cycles to off",
			mode:         permission.BouncerEnforce,
			wantLabelHas: []string{"Enforce", "Off"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := styles.TokyoNight()
			com := &common.Common{
				Styles:    &s,
				Workspace: &bouncerCommandsWorkspace{cfg: testCommandsConfig(), configured: true, mode: tc.mode},
			}
			c := &Commands{com: com}

			item := findCommandItem(c.defaultCommands(), "cycle_bouncer")
			require.NotNil(t, item)
			for _, want := range tc.wantLabelHas {
				require.Contains(t, item.title, want)
			}
			require.Equal(t, ActionCycleBouncerMode{}, item.Action())
		})
	}
}

func TestBouncerModeLabel(t *testing.T) {
	t.Parallel()

	require.Equal(t, "Off", bouncerModeLabel(permission.BouncerOff))
	require.Equal(t, "Shadow", bouncerModeLabel(permission.BouncerShadow))
	require.Equal(t, "Enforce", bouncerModeLabel(permission.BouncerEnforce))
}

func TestNextBouncerMode(t *testing.T) {
	t.Parallel()

	require.Equal(t, permission.BouncerShadow, nextBouncerMode(permission.BouncerOff))
	require.Equal(t, permission.BouncerEnforce, nextBouncerMode(permission.BouncerShadow))
	require.Equal(t, permission.BouncerOff, nextBouncerMode(permission.BouncerEnforce))
}

func TestDefaultCommands_ReloadConfig(t *testing.T) {
	t.Parallel()

	s := styles.TokyoNight()
	com := &common.Common{
		Styles:    &s,
		Workspace: &bouncerCommandsWorkspace{cfg: testCommandsConfig()},
	}
	c := &Commands{com: com}
	items := c.defaultCommands()

	require.Nil(t, findCommandItem(items, "reload_plugins"))
	item := findCommandItem(items, "reload_config")
	require.NotNil(t, item)
	require.Equal(t, "Reload Config & Plugins", item.title)
	require.Equal(t, ActionReloadConfig{}, item.Action())
	require.Contains(t, item.Filter(), "reload plugins")
	require.Contains(t, item.Filter(), "reload config")
}

func TestDefaultCommands_ReloadInstance(t *testing.T) {
	t.Parallel()

	s := styles.TokyoNight()
	com := &common.Common{
		Styles:    &s,
		Workspace: &bouncerCommandsWorkspace{cfg: testCommandsConfig()},
	}
	c := &Commands{com: com}
	item := findCommandItem(c.defaultCommands(), "reload_instance")
	require.NotNil(t, item)
	require.Equal(t, "Reload Instance", item.title)
	require.Equal(t, ActionReloadInstance{}, item.Action())
	require.Contains(t, item.Filter(), "restart")
}

func TestDefaultCommands_MouseToggleLabel(t *testing.T) {
	t.Parallel()

	off := false
	for name, tc := range map[string]struct {
		tui  *config.TUIOptions
		want string
	}{
		"mouse unset": {&config.TUIOptions{}, "Disable Mouse"},
		"mouse off":   {&config.TUIOptions{Mouse: &off}, "Enable Mouse"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testCommandsConfig()
			cfg.Options = &config.Options{TUI: tc.tui}
			s := styles.TokyoNight()
			c := &Commands{com: &common.Common{Styles: &s, Workspace: &bouncerCommandsWorkspace{cfg: cfg}}}

			item := findCommandItem(c.defaultCommands(), "toggle_mouse")
			require.NotNil(t, item)
			require.Equal(t, tc.want, item.title)
			require.Equal(t, ActionToggleMouseSupport{}, item.Action())
		})
	}
}

func TestDefaultCommandsListFeatureEntriesInOrderBeforeBrowseSkills(t *testing.T) {
	t.Parallel()

	s := styles.TokyoNight()
	com := &common.Common{Styles: &s, Workspace: &bouncerCommandsWorkspace{cfg: testCommandsConfig()}}
	c, err := NewCommands(com, "", false, false, false, false, nil, nil)
	require.NoError(t, err)
	first := NewCommandItem(&s, "feature_first", "First", "", ActionClose{})
	second := NewCommandItem(&s, "feature_second", "Second", "", ActionClose{})
	c.SetFeatureEntries([]*CommandItem{first, second})

	var items []*CommandItem
	for _, it := range c.list.FilteredItems() {
		items = append(items, it.(*CommandItem))
	}
	at := func(id string) int {
		return slices.IndexFunc(items, func(item *CommandItem) bool { return item.ID() == id })
	}
	require.Equal(t, at("feature_first")+1, at("feature_second"))
	require.Equal(t, at("feature_second")+1, at("browse_skills"))
	require.Equal(t, at("toggle_mouse")+1, at("feature_first"))
}

func TestUserCommandActionCarriesItsProblems(t *testing.T) {
	t.Parallel()

	s := styles.TokyoNight()
	com := &common.Common{Styles: &s, Workspace: &bouncerCommandsWorkspace{cfg: testCommandsConfig()}}
	cmd := commands.CustomCommand{
		ID: "project:demo", Name: "demo", DisplayName: "demo-2", Description: "Demo", ArgumentHint: "[x]",
		Content: "BODY", Source: "project", Location: "/p/COMMAND.md",
		Problems: []string{"broken"}, Skills: []string{"go-style"},
	}
	c, err := NewCommands(com, "", false, false, false, false, []commands.CustomCommand{cmd}, nil)
	require.NoError(t, err)
	c.setCommandItems(UserCommands)
	item, ok := c.list.SelectedItem().(*CommandItem)
	require.True(t, ok)
	action, ok := item.Action().(ActionRunCustomCommand)
	require.True(t, ok)
	require.Equal(t, ActionRunCustomCommand{
		Name: "demo-2", Content: "BODY", Skills: []string{"go-style"}, Location: "/p/COMMAND.md", Problems: []string{"broken"},
	}, action)
}

func TestChiefWindowPaletteHidesTheSessionCommands(t *testing.T) {
	t.Parallel()

	s := styles.TokyoNight()
	com := &common.Common{Styles: &s, Workspace: &bouncerCommandsWorkspace{cfg: testCommandsConfig()}}
	c, err := NewCommands(com, "", true, false, false, false, nil, nil)
	require.NoError(t, err)
	c.SetChiefWindow()

	items := c.defaultCommands()
	require.Nil(t, findCommandItem(items, "new_session"))
	require.Nil(t, findCommandItem(items, "switch_session"))
	require.NotNil(t, findCommandItem(items, "tree"))
}
