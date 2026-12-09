package model

import (
	"context"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

func TestCurrentModelSupportsImages(t *testing.T) {
	t.Parallel()

	t.Run("returns false when config is nil", func(t *testing.T) {
		t.Parallel()

		ui := newTestUIWithConfig(t, nil)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns false when orchestrator agent is missing", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[string, config.ProviderConfig](),
			Agents:    map[string]config.Agent{},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns false when model is not found", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[string, config.ProviderConfig](),
			Agents: map[string]config.Agent{
				config.AgentOrchestrator: {Model: string(config.SelectedModelTypeLarge)},
			},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns true when current model supports images", func(t *testing.T) {
		t.Parallel()

		providers := csync.NewMap[string, config.ProviderConfig]()
		providers.Set("test-provider", config.ProviderConfig{
			ID: "test-provider",
			Models: []catwalk.Model{
				{ID: "test-model", SupportsImages: true},
			},
		})

		cfg := &config.Config{
			Models: map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {
					Provider: "test-provider",
					Model:    "test-model",
				},
			},
			Providers: providers,
			Agents: map[string]config.Agent{
				config.AgentOrchestrator: {Model: string(config.SelectedModelTypeLarge)},
			},
		}

		ui := newTestUIWithConfig(t, cfg)
		require.True(t, ui.currentModelSupportsImages())
	})
}

func newTestUIWithConfig(t *testing.T, cfg *config.Config) *UI {
	t.Helper()

	return &UI{
		com: &common.Common{
			Workspace: &testWorkspace{cfg: cfg},
		},
	}
}

// testWorkspace is a minimal [workspace.Workspace] stub for unit tests.
// The bouncer-related fields are configurable so tests can exercise the
// palette toggle, header/sidebar indicator, and startup triage nudge.
type testWorkspace struct {
	workspace.Workspace
	cfg  *config.Config
	jobs map[string][]shell.JobInfo

	bouncerConfigured bool
	bouncerMode       permission.BouncerMode
	bouncerSetCalls   []permission.BouncerMode

	unresolvedCount int
	unresolvedErr   error
	lastTriage      time.Time

	yolo config.YoloLevel
}

func (testWorkspace) ChiefSessionID() string { return "" }

func (w *testWorkspace) ListSessionJobs(sessionID string) []shell.JobInfo {
	return w.jobs[sessionID]
}

func (w *testWorkspace) Config() *config.Config {
	return w.cfg
}

func (*testWorkspace) WorkingDir() string { return "" }

func (*testWorkspace) LSPGetStates() map[string]workspace.LSPClientInfo { return nil }

func (*testWorkspace) AgentIsReady() bool { return false }

func (w *testWorkspace) PermissionYoloLevel() config.YoloLevel { return w.yolo }

func (w *testWorkspace) PermissionSetYoloLevel(level config.YoloLevel) { w.yolo = level }

func (w *testWorkspace) PermissionBouncerConfigured() bool { return w.bouncerConfigured }

func (w *testWorkspace) PermissionBouncerMode() permission.BouncerMode {
	return w.bouncerMode
}

func (w *testWorkspace) PermissionSetBouncerMode(mode permission.BouncerMode) {
	w.bouncerSetCalls = append(w.bouncerSetCalls, mode)
	w.bouncerMode = mode
}

func (w *testWorkspace) PermissionUnresolvedCount(context.Context, time.Time) (int, error) {
	return w.unresolvedCount, w.unresolvedErr
}

func (w *testWorkspace) PermissionLastTriage() time.Time { return w.lastTriage }

func (*testWorkspace) SetComposerState(string, bool, bool, bool) {}

func TestExtractSlashArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		textValue string
		cmdName   string
		want      string
	}{
		{
			name:      "command with args",
			textValue: "/commit fix typo",
			cmdName:   "commit",
			want:      "fix typo",
		},
		{
			name:      "command only no args",
			textValue: "/commit",
			cmdName:   "commit",
			want:      "",
		},
		{
			name:      "leading spaces trimmed",
			textValue: "/commit  extra spaces",
			cmdName:   "commit",
			want:      "extra spaces",
		},
		{
			name:      "no prefix match",
			textValue: "/other stuff",
			cmdName:   "commit",
			want:      "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := extractSlashArgs(tc.textValue, tc.cmdName)
			require.Equal(t, tc.want, got)
		})
	}
}

type workingDirWorkspace struct {
	testWorkspace
	dir string
}

func (w *workingDirWorkspace) WorkingDir() string { return w.dir }

func TestToolItemOptions(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{Options: &config.Options{ExpandedTools: []string{"bash"}}}
	ui := &UI{com: &common.Common{
		Workspace: &workingDirWorkspace{testWorkspace: testWorkspace{cfg: cfg}, dir: "/repo"},
	}}

	opts := ui.toolItemOptions()

	require.Equal(t, "/repo", opts.WorkingDir)
	require.Equal(t, []string{"bash"}, opts.ExpandedPatterns)
}
