package config_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOptionsChiefClosePrompt(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		opts *config.Options
		want string
	}{
		"nil options": {opts: nil, want: config.DefaultChiefClosePrompt},
		"unset":       {opts: &config.Options{}, want: config.DefaultChiefClosePrompt},
		"blank":       {opts: &config.Options{Chief: &config.ChiefOptions{ClosePrompt: "  "}}, want: config.DefaultChiefClosePrompt},
		"set":         {opts: &config.Options{Chief: &config.ChiefOptions{ClosePrompt: "Follow hub/wrap.md."}}, want: "Follow hub/wrap.md."},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, tc.opts.ChiefClosePrompt())
		})
	}
}

func TestDefaultChiefClosePrompt(t *testing.T) {
	t.Parallel()
	require.Equal(t, "You are being closed. Make sure everything worth keeping from this conversation is recorded in the topic files and committed, then report what you recorded.", config.DefaultChiefClosePrompt)
}
