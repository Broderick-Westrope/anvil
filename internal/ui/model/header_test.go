package model

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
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

// topicsWorkspace works in ~/dev/topics.
type topicsWorkspace struct{ *testWorkspace }

func (topicsWorkspace) WorkingDir() string { return filepath.Join(home.Dir(), "dev", "topics") }

func renderChipsHeader(t *testing.T, width int, chips []headerChip) string {
	t.Helper()
	cfg := &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}
	com := common.DefaultCommon(topicsWorkspace{&testWorkspace{cfg: cfg}})
	h := newHeader(com)
	sess := &session.Session{ID: "s1", Title: "Chief of staff"}
	scr := uv.NewScreenBuffer(width, 1)
	h.drawHeader(scr, uv.Rect(0, 0, width, 1), sess, true, false, width, chips)
	return strings.TrimRight(ansi.Strip(scr.Render()), " ")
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

	t.Run("all shown left of the details when wide", func(t *testing.T) {
		t.Parallel()
		got := renderChipsHeader(t, 160, oneOfEachChip())
		require.Contains(t, got, "? 1  × 1  ✓ 1  ● 1  ! 1  ~/dev/topics")
		require.Contains(t, got, " ANVIL • Chief of staff ")
		require.True(t, strings.HasSuffix(got, "ctrl+d open"), got)
	})

	t.Run("pinned chips stay at 80 columns", func(t *testing.T) {
		t.Parallel()
		got := renderChipsHeader(t, 80, oneOfEachChip())
		require.Contains(t, got, "? 1  × 1")
		require.Contains(t, got, "~/dev/topics")
		require.LessOrEqual(t, ansi.StringWidth(got), 80)
	})

	t.Run("unpinned chips drop from the last", func(t *testing.T) {
		t.Parallel()
		got := renderChipsHeader(t, 40, oneOfEachChip())
		require.Contains(t, got, "? 1  × 1")
		require.NotContains(t, got, "! 1")
		require.NotContains(t, got, "ctrl+d", "the hint goes before chips")
		require.LessOrEqual(t, ansi.StringWidth(got), 40)
	})
}
