package tools

import "charm.land/fantasy"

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

// refuseGoneDir returns the refusal to make directories when the dir
// check fails, and false when the tool may go on.
func (o fileToolOptions) refuseGoneDir() (fantasy.ToolResponse, bool) {
	if o.dirCheck == nil {
		return fantasy.ToolResponse{}, false
	}
	if err := o.dirCheck(); err != nil {
		return fantasy.NewTextErrorResponse("Nothing was written: " + err.Error() + ". Anvil is stopping this directory's host."), true
	}
	return fantasy.ToolResponse{}, false
}
