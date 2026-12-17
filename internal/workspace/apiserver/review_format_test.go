package apiserver

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAReviewNamesWhereEachCommentIs(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		comment reviewComment
		want    string
	}{
		"a range":          {comment: reviewComment{Path: "a.go", Line: 3, EndLine: 5, Body: " x "}, want: "\n- a.go:3-5: x"},
		"one line":         {comment: reviewComment{Path: "a.go", Line: 3, Body: "x"}, want: "\n- a.go:3: x"},
		"a one-line range": {comment: reviewComment{Path: "a.go", Line: 3, EndLine: 3, Body: "x"}, want: "\n- a.go:3: x"},
		"the whole file":   {comment: reviewComment{Path: "a.go", Body: "x"}, want: "\n- a.go: x"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := formatReview(reviewParams{Worktree: "/w", Branch: "b", Comments: []reviewComment{tc.comment}})
			require.Equal(t, "Review comments sent from the editor on b in /w:\n"+tc.want, got)
		})
	}
}

func TestWithinCountsOnlyPathsInsideTheDir(t *testing.T) {
	t.Parallel()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	dir := filepath.Join(parent, "repo")
	tests := map[string]struct {
		path string
		want bool
	}{
		"a file inside":            {path: filepath.Join(dir, "a.go"), want: true},
		"the dir itself":           {path: dir, want: true},
		"a file named ..notes":     {path: filepath.Join(dir, "..notes"), want: true},
		"a sibling":                {path: filepath.Join(parent, "x"), want: false},
		"the parent":               {path: parent, want: false},
		"a path Rel can't compare": {path: "a.go", want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, within(dir, tc.path))
		})
	}
}
