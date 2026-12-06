package list

import (
	"github.com/sahilm/fuzzy"
)

// FilterableItem is an item that can be filtered via a query.
type FilterableItem interface {
	Item
	// Filter returns the value to be used for filtering.
	Filter() string
}

// MatchSettable is an interface for items that can have their match indexes
// and match score set.
type MatchSettable interface {
	SetMatch(fuzzy.Match)
}

// FilterableList is a list that takes filterable items that can be filtered
// via a settable query.
type FilterableList struct {
	*List
	items []FilterableItem
	// leading are listed first, whatever the query.
	leading []FilterableItem
	query   string
}

// NewFilterableList creates a new filterable list.
func NewFilterableList(items ...FilterableItem) *FilterableList {
	f := &FilterableList{
		List:  NewList(),
		items: items,
	}
	f.RegisterRenderCallback(FocusedRenderCallback(f.List))
	f.SetItems(items...)
	return f
}

// SetItems sets the list items and updates the filtered items.
func (f *FilterableList) SetItems(items ...FilterableItem) {
	f.items = items
	f.List.SetItems(f.FilteredItems()...)
}

// AppendItems appends items to the list and updates the filtered items.
func (f *FilterableList) AppendItems(items ...FilterableItem) {
	f.items = append(f.items, items...)
	f.List.SetItems(f.FilteredItems()...)
}

// PrependItems prepends items to the list and updates the filtered items.
func (f *FilterableList) PrependItems(items ...FilterableItem) {
	f.items = append(items, f.items...)
	f.List.SetItems(f.FilteredItems()...)
}

// SetLeading lists items ahead of the filtered items, whatever the query,
// with no match highlighted. A caller that matches items its own way,
// such as by ID, shows those matches here.
func (f *FilterableList) SetLeading(items ...FilterableItem) {
	f.leading = items
	f.List.SetItems(f.FilteredItems()...)
}

// Items returns the unfiltered source items.
func (f *FilterableList) Items() []FilterableItem {
	return f.items
}

// SetFilter sets the filter query and updates the list items.
func (f *FilterableList) SetFilter(q string) {
	f.query = q
	f.List.SetItems(f.FilteredItems()...)
	f.ScrollToTop()
}

// FilterableItemsSource is a type that implements [fuzzy.Source] for filtering
// [FilterableItem]s.
type FilterableItemsSource []FilterableItem

// Len returns the length of the source.
func (f FilterableItemsSource) Len() int {
	return len(f)
}

// String returns the string representation of the item at index i.
func (f FilterableItemsSource) String(i int) string {
	return f[i].Filter()
}

// FilteredItems returns the visible items after filtering: the leading
// items, then the items that match the query.
func (f *FilterableList) FilteredItems() []Item {
	items := []Item{}
	for _, item := range f.leading {
		items = append(items, clearMatch(item))
	}
	if f.query == "" {
		for _, item := range f.items {
			items = append(items, clearMatch(item))
		}
		return items
	}

	source := FilterableItemsSource(f.items)
	for _, match := range fuzzy.FindFrom(f.query, source) {
		item := source[match.Index]
		if ms, ok := item.(MatchSettable); ok {
			ms.SetMatch(match)
			item = ms.(FilterableItem)
		}
		items = append(items, item)
	}
	return items
}

func clearMatch(item FilterableItem) Item {
	if ms, ok := item.(MatchSettable); ok {
		ms.SetMatch(fuzzy.Match{})
	}
	return item
}

// Render renders the filterable list.
func (f *FilterableList) Render() string {
	f.List.SetItems(f.FilteredItems()...)
	return f.List.Render()
}
