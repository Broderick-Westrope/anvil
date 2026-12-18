package tools

import (
	"fmt"
	"os"
	"path/filepath"

	"charm.land/fantasy"
)

// FileToolOption configures the edit, write and multiedit tools.
type FileToolOption func(*fileToolOptions)

type fileToolOptions struct {
	dirCheck func() error
}

// WithDirCheck makes the tools refuse to create a file's parent
// directories while check fails, such as once a host's working directory
// is removed, so a running turn can't make it again.
func WithDirCheck(check func() error) FileToolOption {
	return func(o *fileToolOptions) { o.dirCheck = check }
}

func newFileToolOptions(opts []FileToolOption) fileToolOptions {
	var o fileToolOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// makeParentDirs makes path's parent directories and reports true, or,
// while the dir check fails, makes nothing and reports false with the
// refusal to answer the model with.
func (o fileToolOptions) makeParentDirs(path string) (fantasy.ToolResponse, bool, error) {
	if o.dirCheck != nil {
		if err := o.dirCheck(); err != nil {
			return fantasy.NewTextErrorResponse("Nothing was written: " + err.Error() + ". Anvil is stopping this directory's host."), false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fantasy.ToolResponse{}, false, fmt.Errorf("create parent directories: %w", err)
	}
	return fantasy.ToolResponse{}, true, nil
}
