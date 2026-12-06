package list

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// filterItem is a FilterableItem whose filter value is its body.
type filterItem struct {
	*trackedItem
}

func (f filterItem) Filter() string { return f.body }

func newFilterItems(bodies ...string) []FilterableItem {
	items := make([]FilterableItem, len(bodies))
	for i, body := range bodies {
		items[i] = filterItem{newTrackedItem(body, body, true)}
	}
	return items
}

func selectedBody(t *testing.T, f *FilterableList) string {
	t.Helper()
	item, ok := f.SelectedItem().(filterItem)
	require.True(t, ok, "expected a selected item")
	return item.body
}

// The rebuild methods must keep the active query applied without waiting
// for the next Render, otherwise the selection index points into the
// unfiltered items until a frame is drawn.
func TestFilterableList_RebuildKeepsFilter(t *testing.T) {
	t.Parallel()

	bodies := []string{"alpha", "beta", "gamma", "delta"}
	for _, tc := range []struct {
		name    string
		rebuild func(f *FilterableList)
		want    []string
	}{
		{"SetItems", func(f *FilterableList) { f.SetItems(newFilterItems(bodies...)...) }, []string{"gamma"}},
		{"AppendItems", func(f *FilterableList) { f.AppendItems(newFilterItems("gammaray")...) }, []string{"gamma", "gammaray"}},
		{"PrependItems", func(f *FilterableList) { f.PrependItems(newFilterItems("agamma")...) }, []string{"agamma", "gamma"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := NewFilterableList(newFilterItems(bodies...)...)
			f.SetFilter("gamma")
			tc.rebuild(f)

			require.Equal(t, len(tc.want), f.Len())
			got := make([]string, 0, f.Len())
			for i := range f.Len() {
				f.SetSelected(i)
				got = append(got, selectedBody(t, f))
			}
			require.ElementsMatch(t, tc.want, got)
		})
	}
}

func TestFilterableList_SetItemsKeepsFilteredSelection(t *testing.T) {
	t.Parallel()

	f := NewFilterableList(newFilterItems("alpha", "beta", "gamma", "delta")...)
	f.SetFilter("delta")
	f.SetSelected(0)
	require.Equal(t, "delta", selectedBody(t, f))

	f.SetItems(newFilterItems("alpha", "beta", "gamma", "delta")...)
	require.Equal(t, "delta", selectedBody(t, f))
}

func TestFilterableList_SetItemsWithoutFilterShowsAll(t *testing.T) {
	t.Parallel()

	f := NewFilterableList()
	f.SetItems(newFilterItems("alpha", "beta")...)
	require.Equal(t, 2, f.Len())
	require.Len(t, f.Items(), 2)
}

func filteredBodies(t *testing.T, f *FilterableList) []string {
	t.Helper()
	var got []string
	for _, item := range f.FilteredItems() {
		got = append(got, item.(filterItem).body)
	}
	return got
}

func TestFilterableList_LeadingItemsComeFirstWhateverTheQuery(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		query string
		want  []string
	}{
		"no query":       {query: "", want: []string{"zulu", "alpha", "gamma"}},
		"matching query": {query: "gamma", want: []string{"zulu", "gamma"}},
		"no match":       {query: "xyz", want: []string{"zulu"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := NewFilterableList(newFilterItems("alpha", "gamma")...)
			f.SetFilter(tc.query)
			f.SetLeading(newFilterItems("zulu")...)

			require.Equal(t, tc.want, filteredBodies(t, f))
			require.Equal(t, len(tc.want), f.Len(), "setting leading items refreshes the list")
		})
	}
}

func TestFilterableList_ClearingLeadingItems(t *testing.T) {
	t.Parallel()

	f := NewFilterableList(newFilterItems("alpha")...)
	f.SetLeading(newFilterItems("zulu")...)
	f.SetLeading()

	require.Equal(t, []string{"alpha"}, filteredBodies(t, f))
}
