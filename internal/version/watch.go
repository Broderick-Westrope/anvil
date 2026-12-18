package version

import (
	"fmt"
	"os"
)

// FileWatch reads the build ID of the binary at a path, hashing it again
// only when its identity, size, or modification or change time changed
// since the last read: a host polls its executable each minute, and
// hashing the whole binary every time costs real CPU across hosts.
type FileWatch struct {
	path string
	hash func(path string) (string, error)
	// last is the file as last hashed, with its change time and ID.
	last   os.FileInfo
	lastC  int64
	lastID string
	hashed bool
}

// NewFileWatch watches the binary at path.
func NewFileWatch(path string) *FileWatch {
	return &FileWatch{path: path, hash: FileBuildID}
}

// BuildID returns the build ID of the file at the path now.
func (w *FileWatch) BuildID() (string, error) {
	info, err := os.Stat(w.path)
	if err != nil {
		return "", fmt.Errorf("read build ID: %w", err)
	}
	ctime := changeTime(w.path)
	if w.hashed && os.SameFile(w.last, info) && info.Size() == w.last.Size() &&
		info.ModTime().Equal(w.last.ModTime()) && ctime == w.lastC {
		return w.lastID, nil
	}
	id, err := w.hash(w.path)
	if err != nil {
		return "", err
	}
	w.last, w.lastC, w.lastID, w.hashed = info, ctime, id, true
	return id, nil
}
