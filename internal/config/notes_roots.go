package config

import (
	"path/filepath"

	"github.com/Broderick-Westrope/anvil/internal/home"
)

// ResolvedNotesRoots is options.notes_roots as absolute paths with symlinks
// resolved, as the change reader resolves worktrees. Relative roots are left
// out, since no directory says what they're relative to.
func (c *Config) ResolvedNotesRoots() []string {
	if c == nil || c.Options == nil {
		return nil
	}
	var roots []string
	for _, root := range c.Options.NotesRoots {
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
