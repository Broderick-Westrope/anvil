package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// clock is a settable now for tests.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestThreeHostsDyingWithinAMinuteOfStartingInTenMinutesAreFailing(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		// lives are how long each started host ran, started a minute
		// apart.
		lives []time.Duration
		// after is how long after the last exit failing is asked.
		after time.Duration
		want  bool
	}{
		"three quick deaths":           {lives: []time.Duration{time.Second, time.Second, time.Second}, want: true},
		"two quick deaths":             {lives: []time.Duration{time.Second, time.Second}},
		"one lived a minute":           {lives: []time.Duration{time.Second, time.Minute, time.Second}},
		"one died just under a minute": {lives: []time.Duration{time.Second, time.Minute - time.Millisecond, time.Second}, want: true},
		"oldest aged out":              {lives: []time.Duration{time.Second, time.Second, time.Second}, after: 8 * time.Minute},
		"oldest just inside":           {lives: []time.Duration{time.Second, time.Second, time.Second}, after: 8*time.Minute - time.Millisecond, want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &clock{t: time.Unix(1_000_000, 0)}
			starts := newHostStarts(c.now)
			for _, life := range tc.lives {
				started := c.t
				c.t = started.Add(life)
				starts.exited(started)
				c.t = started.Add(time.Minute)
			}
			c.t = c.t.Add(-time.Minute + tc.lives[len(tc.lives)-1] + tc.after)

			require.Equal(t, tc.want, starts.failing())
		})
	}
}
