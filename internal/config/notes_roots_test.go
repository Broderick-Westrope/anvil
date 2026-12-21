package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/stretchr/testify/require"
)

func TestNotesRootsAreAbsoluteWithHomeAndSymlinksResolved(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	real := filepath.Join(dir, "real")
	require.NoError(t, os.Mkdir(real, 0o755))
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(real, link))
	missing := filepath.Join(dir, "missing") + string(filepath.Separator)
	cfg := &config.Config{Options: &config.Options{NotesRoots: []string{link, "notes", "~/notes-for-a-test", missing}}}

	got := cfg.ResolvedNotesRoots()

	require.Equal(t, []string{real, filepath.Join(home.Dir(), "notes-for-a-test"), filepath.Join(dir, "missing")}, got)
}

func TestNoOptionsMeanNoNotesRoots(t *testing.T) {
	t.Parallel()
	var none *config.Config
	require.Empty(t, none.ResolvedNotesRoots())
	require.Empty(t, (&config.Config{}).ResolvedNotesRoots())
}
