package jobstore

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStartTicks(t *testing.T) {
	t.Parallel()
	// Field 22 overall: the 20th after the command name.
	rest := " S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 424242 19 20"
	tests := map[string]struct {
		stat string
		want int64
		ok   bool
	}{
		"plain name":                       {stat: "123 (anvil)" + rest, want: 424242, ok: true},
		"name closing at the start":        {stat: ")" + rest, want: 424242, ok: true},
		"exactly twenty fields":            {stat: "123 (anvil) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 424242", want: 424242, ok: true},
		"name with spaces and parens":      {stat: "123 (my (odd) proc)" + rest, want: 424242, ok: true},
		"too few fields":                   {stat: "123 (anvil) S 1 2", ok: false},
		"no command name":                  {stat: "garbage", ok: false},
		"start ticks that aren't a number": {stat: "123 (anvil) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 x", ok: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := startTicks([]byte(tt.stat))
			require.Equal(t, tt.ok, ok)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestSaltOf(t *testing.T) {
	t.Parallel()
	// "ab" hashes to 97*31+98 = 3105, kept in the high 32 bits.
	require.Equal(t, int64(3105)<<32, saltOf([]byte("ab\n")))
}
