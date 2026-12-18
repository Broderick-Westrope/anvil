package session

import "path/filepath"

// InDir reports whether the session's working directory is dir, an
// absolute path with symlinks resolved. Sessions store the directory as
// their process saw it, which may run through a symlink.
func (s Session) InDir(dir string) bool {
	workingDir := filepath.Clean(s.WorkingDir)
	if resolved, err := filepath.EvalSymlinks(workingDir); err == nil {
		workingDir = resolved
	}
	return workingDir == dir
}
