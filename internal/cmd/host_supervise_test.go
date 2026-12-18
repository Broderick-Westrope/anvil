package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestAStartLogTailIsItsLastTwentyLines(t *testing.T) {
	t.Parallel()
	var lines []string
	for i := range 25 {
		lines = append(lines, fmt.Sprintf("line %d", i+1))
	}
	tests := map[string]struct {
		content string
		want    string
	}{
		"long":                {content: strings.Join(lines, "\n") + "\n", want: strings.Join(lines[5:], "\n")},
		"short":               {content: "panic: boom\ngoroutine 1\n", want: "panic: boom\ngoroutine 1"},
		"no trailing newline": {content: "a\nb", want: "a\nb"},
		"empty":               {content: "", want: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "k.start.log")
			require.NoError(t, os.WriteFile(path, []byte(tc.content), 0o600))

			require.Equal(t, tc.want, startLogTail(path))
		})
	}
}

func TestAMissingStartLogHasNoTail(t *testing.T) {
	t.Parallel()

	require.Empty(t, startLogTail(filepath.Join(t.TempDir(), "gone.start.log")))
}
