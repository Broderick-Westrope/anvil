package list

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// newLinesList builds a list of items each n lines tall, with a gap of 1
// and a view of height rows.
func newLinesList(height int, lines ...int) *List {
	items := make([]Item, len(lines))
	for i, n := range lines {
		items[i] = newTrackedItem("", strings.TrimSuffix(strings.Repeat("x\n", n), "\n"), true)
	}
	l := NewList(items...)
	l.SetGap(1)
	l.SetSize(10, height)
	return l
}

func TestList_SetScrollPosition(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		idx, line         int
		wantIdx, wantLine int
	}{
		"inside an item":             {idx: 1, line: 2, wantIdx: 1, wantLine: 2},
		"an item's first line":       {idx: 2, line: 0, wantIdx: 2, wantLine: 0},
		"negative from past the end": {idx: 9, line: -2, wantIdx: 2, wantLine: 5},
		"line past the item":         {idx: 1, line: 50, wantIdx: 1, wantLine: 6},
		"index past the end":         {idx: 9, line: 0, wantIdx: 2, wantLine: 6},
		"clamped to the bottom":      {idx: 3, line: 3, wantIdx: 2, wantLine: 6},
		"negative index":             {idx: -2, line: 1, wantIdx: 0, wantLine: 1},
		"negative line walks back":   {idx: 2, line: -2, wantIdx: 1, wantLine: 5},
		"negative line to the gap":   {idx: 2, line: -1, wantIdx: 1, wantLine: 6},
		"negative line at the top":   {idx: 0, line: -3, wantIdx: 0, wantLine: 0},
		"negative across two items":  {idx: 2, line: -8, wantIdx: 0, wantLine: 6},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Items of 6, 6, 6 and 3 lines: 24 rows with gaps.
			l := newLinesList(4, 6, 6, 6, 3)
			l.SetScrollPosition(tc.idx, tc.line)
			idx, line := l.ScrollPosition()
			require.Equal(t, tc.wantIdx, idx)
			require.Equal(t, tc.wantLine, line)
		})
	}
}

func TestList_SetScrollPosition_Empty(t *testing.T) {
	t.Parallel()

	l := NewList()
	l.SetScrollPosition(3, 2)
	idx, line := l.ScrollPosition()
	require.Zero(t, idx)
	require.Zero(t, line)
}

func TestList_SetScrollPosition_NegativeLinePutsItemOnRow(t *testing.T) {
	t.Parallel()

	l := newLinesList(10, 6, 6, 6, 3)
	l.SetScrollPosition(2, -3)
	require.Equal(t, 3, l.ItemRow(2))
}

func TestList_SetScrollPosition_ClampsOnlyPastTheBottom(t *testing.T) {
	t.Parallel()

	// Items of 10, 2 and 2 lines: the bottom is item 1, line 1.
	l := newLinesList(4, 10, 2, 2)
	l.SetScrollPosition(0, 5)
	idx, line := l.ScrollPosition()
	require.Equal(t, []int{0, 5}, []int{idx, line}, "a line deeper than the bottom's, in an earlier item, isn't clamped")
}

func TestList_ItemRow(t *testing.T) {
	t.Parallel()

	l := newLinesList(4, 6, 6, 6, 3)
	l.SetScrollPosition(1, 2)
	require.Equal(t, -9, l.ItemRow(0), "above the view")
	require.Equal(t, -2, l.ItemRow(1), "the top item, partly scrolled off")
	require.Equal(t, 5, l.ItemRow(2), "below the view")
	require.Equal(t, 12, l.ItemRow(3))
	require.Equal(t, 16, l.ItemRow(9), "past the end is where the next item would start")
}
