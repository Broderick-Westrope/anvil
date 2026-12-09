package model

import (
	"path/filepath"
	"strings"
	"testing"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/fsext"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestRenderHeaderDetails_NoBouncerIndicator(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}

	for _, mode := range []permission.BouncerMode{permission.BouncerOff, permission.BouncerShadow, permission.BouncerEnforce} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			com := common.DefaultCommon(&testWorkspace{cfg: cfg, bouncerConfigured: mode != permission.BouncerOff, bouncerMode: mode})
			got := renderHeaderDetails(com, nil, 0, false, 200)
			require.NotContains(t, got, "bouncer")
		})
	}
}

func renderCompactHeader(t *testing.T, title string, width int) string {
	t.Helper()
	cfg := &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}
	com := common.DefaultCommon(&testWorkspace{cfg: cfg})
	h := newHeader(com)
	sess := &session.Session{ID: "s1", Title: title}
	scr := uv.NewScreenBuffer(width, 1)
	h.drawHeader(scr, uv.Rect(0, 0, width, 1), sess, true, false, width, nil)
	return strings.TrimRight(ansi.Strip(scr.Render()), " ")
}

func TestCompactHeader_SessionTitle(t *testing.T) {
	t.Parallel()

	t.Run("placed right after logo", func(t *testing.T) {
		t.Parallel()
		got := renderCompactHeader(t, "Add session title to compact header", 120)
		require.True(t, strings.HasPrefix(got, " ANVIL • Add session title to compact header "), got)
		require.True(t, strings.HasSuffix(got, "ctrl+d open"), got)
	})

	t.Run("placeholder titles hidden", func(t *testing.T) {
		t.Parallel()
		for _, title := range []string{"", "  ", agent.DefaultSessionName, "New Session"} {
			got := renderCompactHeader(t, title, 120)
			require.NotContains(t, got, "Session", "title %q", title)
			require.True(t, strings.HasPrefix(got, " ANVIL "), got)
			require.False(t, strings.HasPrefix(got, " ANVIL •"), got)
		}
	})

	t.Run("title truncated before metadata", func(t *testing.T) {
		t.Parallel()
		got := renderCompactHeader(t, strings.Repeat("long title ", 10), 80)
		require.Contains(t, got, "…")
		require.True(t, strings.HasSuffix(got, "ctrl+d open"), got)
		require.LessOrEqual(t, ansi.StringWidth(got), 80)
	})

	t.Run("title keeps minimum width when narrow", func(t *testing.T) {
		t.Parallel()
		got := renderCompactHeader(t, "Add session title to compact header", 40)
		require.Contains(t, got, " ANVIL • Add session…")
		require.LessOrEqual(t, ansi.StringWidth(got), 40)
	})

	t.Run("newlines collapsed", func(t *testing.T) {
		t.Parallel()
		got := renderCompactHeader(t, "Fix\nthe   bug", 120)
		require.Contains(t, got, " ANVIL • Fix the bug ")
	})
}

// topicsWorkspace works in ~/dev/topics, with lsp's diagnostics.
type topicsWorkspace struct {
	*testWorkspace
	lsp map[string]workspace.LSPClientInfo
}

func (topicsWorkspace) WorkingDir() string { return filepath.Join(home.Dir(), "dev", "topics") }

func (w topicsWorkspace) LSPGetStates() map[string]workspace.LSPClientInfo { return w.lsp }

// topicsDir is ~/dev/topics as the header shows it, with the platform's
// separator.
func topicsDir() string { return fsext.PrettyPath(filepath.Join(home.Dir(), "dev", "topics")) }

// blankSparkle blanks the sparkle's glyphs, which are random per process,
// leaving its width.
var blankSparkle = strings.NewReplacer("·", " ", "✧", " ", "✦", " ")

func renderTopicsHeader(t *testing.T, ws topicsWorkspace, sess *session.Session, detailsOpen bool, width int, chips []headerChip) string {
	t.Helper()
	if ws.testWorkspace == nil {
		ws.testWorkspace = &testWorkspace{cfg: &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}}
	}
	h := newHeader(common.DefaultCommon(ws))
	scr := uv.NewScreenBuffer(width, 1)
	h.drawHeader(scr, uv.Rect(0, 0, width, 1), sess, true, detailsOpen, width, chips)
	return strings.TrimRight(blankSparkle.Replace(ansi.Strip(scr.Render())), " ")
}

func renderChipsHeader(t *testing.T, width int, chips []headerChip) string {
	t.Helper()
	return renderTopicsHeader(t, topicsWorkspace{}, &session.Session{ID: "s1", Title: "Chief of staff"}, false, width, chips)
}

func oneOfEachChip() []headerChip {
	return []headerChip{
		{text: "? 1", pinned: true},
		{text: "× 1", pinned: true},
		{text: "✓ 1"},
		{text: "● 1"},
		{text: "! 1"},
	}
}

func TestCompactHeaderChips(t *testing.T) {
	t.Parallel()

	dir := topicsDir()
	chips := "? 1  × 1  ✓ 1  ● 1  ! 1  "
	hint := " • ctrl+d open"
	tests := map[string]struct {
		width int
		want  string
	}{
		"the title has room":                {width: 80, want: " ANVIL • Chief of staff    " + chips + dir + hint},
		"the title is cut":                  {width: 66, want: " ANVIL • Ch… " + chips + dir + hint},
		"the title is cut to an ellipsis":   {width: 64, want: " ANVIL • … " + chips + dir + hint},
		"the title drops first":             {width: 63, want: " ANVIL    " + chips + dir + hint},
		"the sparkle drops with it":         {width: 61, want: " ANVIL " + chips + dir + hint},
		"the hint stays while it fits":      {width: 60, want: " ANVIL " + chips + dir + hint},
		"the hint drops before chips":       {width: 45, want: " ANVIL " + chips + dir},
		"unpinned chips drop from the last": {width: 40, want: " ANVIL ? 1  × 1  ✓ 1  ● 1  " + dir},
		"pinned chips stay":                 {width: 30, want: " ANVIL ? 1  × 1  " + dir},
		"the details are cut last":          {width: 20, want: " ANVIL ? 1  × 1  " + ansi.Truncate(dir, 1, "") + "…"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, renderChipsHeader(t, tc.width, oneOfEachChip()))
		})
	}
}

func TestCompactHeaderCutsTheDetailsToFit(t *testing.T) {
	t.Parallel()

	dir := topicsDir()
	tests := map[string]struct {
		width int
		want  string
	}{
		"the details fit":           {width: 39, want: " ANVIL     " + dir + " • ctrl+d open"},
		"the hint is cut":           {width: 30, want: " ANVIL     " + dir + " • ct…"},
		"the directory is cut":      {width: 20, want: " ANVIL     " + ansi.Truncate(dir, 7, "") + "…"},
		"only the ellipsis is left": {width: 13, want: " ANVIL     …"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := renderTopicsHeader(t, topicsWorkspace{}, &session.Session{ID: "s1"}, false, tc.width, nil)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestCompactHeaderDropsEveryUnpinnedChip(t *testing.T) {
	t.Parallel()

	got := renderChipsHeader(t, 21, []headerChip{{text: "✓ 1"}, {text: "● 1"}})
	require.Equal(t, " ANVIL "+topicsDir(), got)
}

func TestCompactHeaderDetails(t *testing.T) {
	t.Parallel()

	providers := csync.NewMap[string, config.ProviderConfig]()
	providers.Set("p", config.ProviderConfig{Models: []catwalk.Model{{ID: "m", ContextWindow: 1000}, {ID: "unsized"}}})
	withModel := func(model string) *testWorkspace {
		return &testWorkspace{cfg: &config.Config{
			Providers: providers,
			Models:    map[config.SelectedModelType]config.SelectedModel{config.SelectedModelTypeLarge: {Provider: "p", Model: model}},
		}}
	}
	sess := &session.Session{ID: "s1", PromptTokens: 200, CompletionTokens: 50}
	tests := map[string]struct {
		ws          topicsWorkspace
		detailsOpen bool
		want        string
	}{
		"the context window used":   {ws: topicsWorkspace{testWorkspace: withModel("m")}, want: " • 25% • ctrl+d open"},
		"no window size":            {ws: topicsWorkspace{testWorkspace: withModel("unsized")}, want: " • ctrl+d open"},
		"the details open":          {detailsOpen: true, want: " • ctrl+d close"},
		"every server's LSP errors": {ws: topicsWorkspace{lsp: map[string]workspace.LSPClientInfo{"go": {DiagnosticCount: 2}, "ts": {DiagnosticCount: 3}}}, want: " • E5 • ctrl+d open"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := renderTopicsHeader(t, tc.ws, sess, tc.detailsOpen, 120, nil)
			require.True(t, strings.HasSuffix(got, " "+topicsDir()+tc.want), got)
		})
	}
}

func TestHeaderDetailsWithoutASession(t *testing.T) {
	t.Parallel()

	providers := csync.NewMap[string, config.ProviderConfig]()
	providers.Set("p", config.ProviderConfig{Models: []catwalk.Model{{ID: "m", ContextWindow: 1000}}})
	cfg := &config.Config{
		Providers: providers,
		Models:    map[config.SelectedModelType]config.SelectedModel{config.SelectedModelTypeLarge: {Provider: "p", Model: "m"}},
	}
	got := ansi.Strip(renderHeaderDetails(common.DefaultCommon(&testWorkspace{cfg: cfg}), nil, 0, false, 200))
	require.Equal(t, " • ctrl+d open ", got)
}
