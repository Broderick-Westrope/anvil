package config_test

import (
	"testing"
	"time"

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

func TestOptionsChiefWatchesDropsEntriesWithoutANameOrCommand(t *testing.T) {
	t.Parallel()
	var none *config.Options
	require.Nil(t, none.ChiefWatches())
	require.Nil(t, (&config.Options{}).ChiefWatches())

	opts := &config.Options{Chief: &config.ChiefOptions{Watches: []config.ChiefWatch{
		{Name: "github", Command: "inbound"},
		{Name: "blank", Command: " \t"},
		{Name: " ", Command: "unnamed"},
		{Name: "tickets", Command: "tickets --new", EveryMinutes: 15},
	}}}
	require.Equal(t, []config.ChiefWatch{
		{Name: "github", Command: "inbound"},
		{Name: "tickets", Command: "tickets --new", EveryMinutes: 15},
	}, opts.ChiefWatches())
}

func TestChiefWatchInterval(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		minutes int
		want    time.Duration
	}{
		"unset":    {minutes: 0, want: time.Hour},
		"negative": {minutes: -5, want: time.Hour},
		"one":      {minutes: 1, want: time.Minute},
		"set":      {minutes: 15, want: 15 * time.Minute},
		"a week":   {minutes: 10080, want: 7 * 24 * time.Hour},
		"too long": {minutes: 1 << 62, want: 7 * 24 * time.Hour},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, config.ChiefWatch{EveryMinutes: tt.minutes}.Interval())
		})
	}
}
