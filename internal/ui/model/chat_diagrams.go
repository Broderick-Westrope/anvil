package model

import (
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
)

// SyncAssistantSegments brings msg's nodes in line with how it should be
// split around its diagrams (see chat.NewAssistantMessageItems). It does
// nothing while the split is unchanged, so streaming updates and repeat
// updates of a finished message keep their items. diagrams is nil when
// diagrams are turned off, and then nothing is ever split.
func (m *Chat) SyncAssistantSegments(sty *styles.Styles, msg *message.Message, diagrams chat.DiagramRenderer) {
	if diagrams == nil {
		return
	}
	idx, ok := m.idInxMap[msg.ID]
	if !ok {
		return
	}
	// The head is the message's first node: text, or a diagram when the
	// message opens with one.
	head, ok := m.items[idx].(chat.SegmentKeyed)
	if !ok {
		return
	}
	if head.SegmentKey() == "" && !chat.MaySplit(msg) {
		// Unsplit and staying so, as on every streaming update.
		return
	}
	n := 1
	for idx+n < len(m.items) && chat.IsSegmentOf(m.items[idx+n].ID(), msg.ID) {
		n++
	}

	want := chat.NewAssistantMessageItems(sty, msg, diagrams)
	if sameSegments(m.items[idx:idx+n], want) {
		return
	}
	// A selection or view on a replaced node moves to the new head.
	for _, item := range m.items[idx : idx+n] {
		delete(m.idInxMap, item.ID())
		m.fold.replaced[item] = want[0]
	}
	m.items = slices.Replace(m.items, idx, idx+n, want...)
	m.reindexFrom(idx)
	m.applyFold(nil, true)
}

// sameSegments reports whether items show what want would.
func sameSegments(items, want []chat.MessageItem) bool {
	if len(items) != len(want) {
		return false
	}
	for i, w := range want {
		have, ok := items[i].(chat.SegmentKeyed)
		wantKeyed, ok2 := w.(chat.SegmentKeyed)
		if !ok || !ok2 || have.SegmentKey() != wantKeyed.SegmentKey() {
			return false
		}
	}
	return true
}

// reindexFrom rebuilds the ID index for every item from idx on, including
// nested tool IDs, as SetMessages does.
func (m *Chat) reindexFrom(idx int) {
	for i := idx; i < len(m.items); i++ {
		item := m.items[i]
		m.idInxMap[item.ID()] = i
		if container, ok := item.(chat.NestedToolContainer); ok {
			for _, nested := range container.NestedTools() {
				m.idInxMap[nested.ID()] = i
			}
		}
	}
}
