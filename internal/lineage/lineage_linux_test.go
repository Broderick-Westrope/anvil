package lineage

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseStat(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		line    string
		name    string
		ppid    int
		hasTTY  bool
		wantErr bool
	}{
		"a terminal":                         {line: "12 (zsh) S 7 12 12 34816 12 4194560", name: "zsh", ppid: 7, hasTTY: true},
		"no terminal":                        {line: "12 (anvil) S 1 12 12 0 -1 4194560", name: "anvil", ppid: 1},
		"spaces and parentheses in the name": {line: "9 (a) b (c)) R 3 9 9 0 -1", name: "a) b (c)", ppid: 3},
		"exactly the fields it reads":        {line: "5 (sh) S 2 5 5 0", name: "sh", ppid: 2},
		"a one-letter name":                  {line: "7 (x) S 3 7 7 0", name: "x", ppid: 3},
		"a name at the start of the line":    {line: "(sh) S 4 1 1 0", name: "sh", ppid: 4},
		"one field short":                    {line: "5 (sh) S 2 5 5", wantErr: true},
		"no closing parenthesis":             {line: "5 (sh S 2 5 5 0", wantErr: true},
		"a parent pid that isn't a number":   {line: "5 (sh) S x 5 5 0", wantErr: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gotName, ppid, hasTTY, err := parseStat(tc.line)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.name, gotName)
			require.Equal(t, tc.ppid, ppid)
			require.Equal(t, tc.hasTTY, hasTTY)
		})
	}
}
