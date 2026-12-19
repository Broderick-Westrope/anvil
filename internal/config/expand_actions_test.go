package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExpandActionsEnabled(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		opts *TUIOptions
		want bool
	}{
		"no tui options": {opts: nil, want: false},
		"unset":          {opts: &TUIOptions{}, want: false},
		"on":             {opts: &TUIOptions{ExpandActions: true}, want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, tc.opts.ExpandActionsEnabled())
		})
	}
}
