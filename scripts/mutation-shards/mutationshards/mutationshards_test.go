package mutationshards_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/scripts/mutation-shards/mutationshards"
	"github.com/stretchr/testify/require"
)

const diff = "300\tinternal/agent/a.go\n" +
	"200\tinternal/agent/b.go\n" +
	"150\tinternal/agent/tools/c.go\n" +
	"100\tinternal/agent/d.go\n" +
	"40\tinternal/session/s.go\n"

func run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := mutationshards.Run(args, strings.NewReader(diff), &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestListSplitsOnlyDirectoriesOverTheBudget(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		budget string
		want   string
	}{
		"over budget":      {budget: "250", want: `["internal/agent:1/3","internal/agent:2/3","internal/agent:3/3","internal/session"]` + "\n"},
		"exactly a budget": {budget: "750", want: `["internal/agent","internal/session"]` + "\n"},
		"one line over":    {budget: "749", want: `["internal/agent:1/2","internal/agent:2/2","internal/session"]` + "\n"},
		"never more shards than files": {
			budget: "1", want: `["internal/agent:1/4","internal/agent:2/4","internal/agent:3/4","internal/agent:4/4","internal/session"]` + "\n",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, errOut, code := run(t, "list", tc.budget, "internal/agent", "internal/session")
			require.Zero(t, code, errOut)
			require.Equal(t, tc.want, out)
		})
	}
}

func TestListWithNoDirectoriesIsAnEmptyArray(t *testing.T) {
	t.Parallel()
	out, errOut, code := run(t, "list", "250")
	require.Zero(t, code, errOut)
	require.Equal(t, "[]\n", out)
}

func TestEachShardExcludesExactlyTheOtherShardsFiles(t *testing.T) {
	t.Parallel()
	// 750 lines in 3 shards: a.go (300), b.go (200) and tools/c.go (150)
	// each start one, then d.go (100) joins the lightest, c.go's.
	tests := map[string]string{
		"internal/agent:1/3": "^b\\.go$\n^d\\.go$\n^tools/c\\.go$\n",
		"internal/agent:2/3": "^a\\.go$\n^d\\.go$\n^tools/c\\.go$\n",
		"internal/agent:3/3": "^a\\.go$\n^b\\.go$\n",
		"internal/session":   "",
	}
	for key, want := range tests {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			out, errOut, code := run(t, "exclude", "250", key)
			require.Zero(t, code, errOut)
			require.Equal(t, want, out)
		})
	}
}

func TestSplitIsBalancedAndCoversEveryFile(t *testing.T) {
	t.Parallel()
	// Unsorted, and named so that name order isn't size order: a split
	// that didn't sort by size, or didn't add up each shard's lines,
	// would deal them differently.
	files := []mutationshards.File{
		{Path: "x/w.go", Added: 100},
		{Path: "x/z.go", Added: 300},
		{Path: "x/v.go", Added: 90},
		{Path: "x/x.go", Added: 150},
		{Path: "x/y.go", Added: 200},
	}
	shards := mutationshards.Split(files, 3)
	var load []int
	seen := map[string]struct{}{}
	for _, s := range shards {
		total := 0
		for _, f := range s {
			total += f.Added
			seen[f.Path] = struct{}{}
		}
		load = append(load, total)
	}
	require.Equal(t, []int{300, 290, 250}, load)
	require.Len(t, seen, len(files))
}

func TestBlankLinesInTheChangedFilesAreSkipped(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	in := "300\tinternal/agent/a.go\n\n300\tinternal/agent/b.go\n"
	code := mutationshards.Run([]string{"list", "300", "internal/agent"}, strings.NewReader(in), &out, &errOut)
	require.Zero(t, code, errOut.String())
	require.Equal(t, `["internal/agent:1/2","internal/agent:2/2"]`+"\n", out.String())
}

func TestBadInputFails(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		args []string
		in   string
		want string
	}{
		"no args":         {args: nil, want: "usage"},
		"zero budget":     {args: []string{"list", "0"}, want: "positive"},
		"word budget":     {args: []string{"list", "many"}, want: "positive"},
		"no tab":          {args: []string{"list", "9"}, in: "12 x.go\n", want: "no tab"},
		"bad count":       {args: []string{"list", "9"}, in: "x\tx.go\n", want: "x.go"},
		"unknown command": {args: []string{"split", "9"}, want: "unknown command"},
		"exclude arity":   {args: []string{"exclude", "9"}, want: "usage"},
		"shard not i/n":   {args: []string{"exclude", "250", "internal/agent:2"}, in: diff, want: "want i/n"},
		"shard past n":    {args: []string{"exclude", "250", "internal/agent:4/3"}, in: diff, want: "between 1 and 3"},
		"shard zero":      {args: []string{"exclude", "250", "internal/agent:0/3"}, in: diff, want: "between 1 and 3"},
		"stale count":     {args: []string{"exclude", "250", "internal/agent:1/2"}, in: diff, want: "now splits"},
		"bad index":       {args: []string{"exclude", "250", "internal/agent:a/3"}, in: diff, want: "invalid syntax"},
		"bad count part":  {args: []string{"exclude", "250", "internal/agent:1/b"}, in: diff, want: "invalid syntax"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out, errOut bytes.Buffer
			code := mutationshards.Run(tc.args, strings.NewReader(tc.in), &out, &errOut)
			require.Equal(t, 1, code)
			require.Contains(t, errOut.String(), tc.want)
		})
	}
}

func TestTheRootDirectoryHoldsEveryFile(t *testing.T) {
	t.Parallel()
	out, errOut, code := run(t, "list", "10000", ".")
	require.Zero(t, code, errOut)
	require.Equal(t, `["."]`+"\n", out)
}
