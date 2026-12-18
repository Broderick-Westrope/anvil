package version

import (
	"fmt"
	"os"
)

type FileWatch struct {
	path   string
	hash   func(path string) (string, error)
	last   os.FileInfo
	lastC  int64
	lastID string
	hashed bool
}

func NewFileWatch(path string) *FileWatch {
	return &FileWatch{path: path, hash: FileBuildID}
}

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
