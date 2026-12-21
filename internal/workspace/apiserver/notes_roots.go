package apiserver

import (
	"path/filepath"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/home"
)

// notesRoots is the config's options.notes_roots as absolute paths with
// symlinks resolved, as the change reader resolves worktrees. Relative
// roots are left out, since no directory says what they're relative to.
func notesRoots(cfg *config.Config) []string {
	if cfg == nil || cfg.Options == nil {
		return nil
	}
	var roots []string
	for _, root := range cfg.Options.NotesRoots {
		root = filepath.Clean(home.Long(root))
		if !filepath.IsAbs(root) {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		roots = append(roots, root)
	}
	return roots
}

// splitRecorded parts changes into those in code repos and those in repos
// at or under one of roots. A linked worktree counts by its repo too, so a
// notes repo's worktree elsewhere is still notes.
func splitRecorded(changes []api.LeadChange, roots []string) (code, recorded []api.LeadChange) {
	for _, c := range changes {
		if underAny(c.Repo, roots) || underAny(c.Worktree, roots) {
			recorded = append(recorded, c)
		} else {
			code = append(code, c)
		}
	}
	return code, recorded
}

func underAny(path string, roots []string) bool {
	if path == "" {
		return false
	}
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
