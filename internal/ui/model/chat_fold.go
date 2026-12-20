package model

import (
	"slices"

	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
)

// turnFolds is the chat's fold state: which turns are open and what the
// last layout hid. The chat keeps every item; the list only gets the
// visible ones (see Chat.applyFold).
type turnFolds struct {
	// userOpen holds, by turn key, whether the reader opened (true) or
	// closed (false) a turn, on its line or with A. A turn not in it
	// follows Chat.startOpen.
	userOpen map[string]bool
	// autoExpanded holds the turns opened for the reader rather than by
	// them: so folding doesn't take rows from under a reader scrolled up,
	// or to show an item navigation selected. They fold again once the
	// view follows the bottom, or once the turn has ended and its rows are
	// off screen.
	autoExpanded map[string]bool
	// summaries are the turns' summary lines, by turn key, kept so a turn
	// keeps its line (and its selection) across layouts.
	summaries map[string]*chat.TurnSummaryItem
	// hiddenBy maps each hidden item to the summary line it is behind:
	// folded items, and footers the line shows.
	hiddenBy map[chat.MessageItem]*chat.TurnSummaryItem
	// folded holds every item last laid out inside a fold, shown or not,
	// so only rows that are newly folding can open a turn for a reader.
	folded map[chat.MessageItem]bool
	// spans are each folded turn's first folded item and reply head, by
	// turn key, for keeping an expanded block in view.
	spans map[string]foldSpan
	// wasOpen holds the turns the last layout showed expanded. A turn just
	// opened for the reader isn't closed until a layout has shown it.
	wasOpen map[string]bool
	// replaced maps items a change swapped out to the item that took
	// their place, so a selection or view on them follows.
	replaced map[list.Item]list.Item
}

// foldSpan is where a turn's fold sits.
type foldSpan struct {
	first, reply chat.MessageItem
}

func newTurnFolds() turnFolds {
	return turnFolds{
		userOpen:     map[string]bool{},
		autoExpanded: map[string]bool{},
		summaries:    map[string]*chat.TurnSummaryItem{},
		hiddenBy:     map[chat.MessageItem]*chat.TurnSummaryItem{},
		folded:       map[chat.MessageItem]bool{},
		spans:        map[string]foldSpan{},
		wasOpen:      map[string]bool{},
		replaced:     map[list.Item]list.Item{},
	}
}

// ToggleAllFolds sets every turn open when any turn on screen is closed,
// and otherwise closed, then re-lays the chat out. It reports whether the
// turns are now open; ok is false, and nothing changes, when no turn has
// folded. A running turn gets the same state, so it folds as A said once
// its reply starts; turns that start later follow tui.expand_actions.
// Closing folds rows even on screen, since the reader asked for it.
func (m *Chat) ToggleAllFolds() (open, ok bool) {
	folds := chat.FoldTurns(m.items)
	if len(folds) == 0 {
		return false, false
	}
	running, isRunning := chat.RunningTurn(m.items)
	if !isRunning {
		running = len(m.items)
	}
	open = !m.foldsOnScreenOpen(folds, running)
	for _, f := range folds {
		m.fold.userOpen[f.Key] = open
	}
	if isRunning {
		m.fold.userOpen[m.items[running].ID()] = open
	}
	clear(m.fold.autoExpanded)
	m.applyFold(nil, false)
	return open, true
}

// foldsOnScreenOpen reports whether every turn with a row on screen, its
// summary line or any item, is open; with none on screen, whether every
// turn is. The running turn, m.items[running:], shows its rows until it
// folds, so it counts as open.
func (m *Chat) foldsOnScreenOpen(folds []chat.TurnFold, running int) bool {
	onScreen := m.itemsOnScreen()
	seen, allOpen := false, true
	for _, item := range m.items[running:] {
		seen = seen || onScreen[item]
	}
	for _, f := range folds {
		s := m.fold.summaries[f.Key]
		shown := s != nil && onScreen[s]
		for _, item := range m.items[f.Start:f.End] {
			shown = shown || onScreen[item]
		}
		if s == nil || !s.Expanded() {
			if shown {
				return false
			}
			allOpen = false
		}
		seen = seen || shown
	}
	return seen || allOpen
}

// itemsOnScreen is the set of list items with a row on screen.
func (m *Chat) itemsOnScreen() map[list.Item]bool {
	onScreen := map[list.Item]bool{}
	start, end := m.list.VisibleItemIndices()
	for i := start; i <= end; i++ {
		onScreen[m.list.ItemAt(i)] = true
	}
	return onScreen
}

// readerSet reports whether the reader opened or closed the turn with key.
func (m *Chat) readerSet(key string) bool {
	_, ok := m.fold.userOpen[key]
	return ok
}

// chosenOpen reports whether the turn with key shows open: as the reader
// set it, or else as turns start.
func (m *Chat) chosenOpen(key string) bool {
	if open, ok := m.fold.userOpen[key]; ok {
		return open
	}
	return m.startOpen
}

// Refold recomputes the turns' folds after their items changed in place,
// such as an assistant message starting its text or finishing.
func (m *Chat) Refold() { m.applyFold(nil, true) }

// applyFold lays the chat out: it works out each turn's fold, decides
// which turns are open, and hands the list the visible items. toggled is
// the summary line the user just toggled, which keeps its row; autoOpen
// lets turns open for a reader scrolled up.
func (m *Chat) applyFold(toggled *chat.TurnSummaryItem, autoOpen bool) {
	folds := chat.FoldTurns(m.items)
	m.updateAutoExpanded(folds, autoOpen)
	m.setVisible(m.layoutFolds(folds), toggled)
	clear(m.fold.replaced)
}

// updateAutoExpanded opens turns whose newly folding rows are on screen
// while the view isn't following, and closes the turns opened for the
// reader that no longer need it.
func (m *Chat) updateAutoExpanded(folds []chat.TurnFold, autoOpen bool) {
	onScreen := m.itemsOnScreen()
	open := map[string]bool{}
	for _, f := range folds {
		from, to := f.FoldedRange()
		shown, newlyFolding := false, false
		for _, item := range m.items[from:to] {
			if onScreen[item] {
				shown = true
				newlyFolding = newlyFolding || !m.fold.folded[item]
			}
		}
		switch {
		case m.fold.autoExpanded[f.Key]:
			open[f.Key] = !m.fold.wasOpen[f.Key] || (!m.follow && (!f.Ended || shown))
		case autoOpen && !m.follow && newlyFolding && !m.readerSet(f.Key):
			open[f.Key] = true
		}
	}
	clear(m.fold.autoExpanded)
	for key, isOpen := range open {
		if isOpen {
			m.fold.autoExpanded[key] = true
		}
	}
}

// layoutFolds returns the visible items for folds: everything outside a
// fold, and for each turn its first item, its folded items when open, its
// reply, its summary line and what follows the reply, less a footer the
// line shows.
func (m *Chat) layoutFolds(folds []chat.TurnFold) []list.Item {
	summaries := make(map[string]*chat.TurnSummaryItem, len(folds))
	clear(m.fold.hiddenBy)
	clear(m.fold.folded)
	clear(m.fold.spans)
	clear(m.fold.wasOpen)
	var visible []list.Item
	pos := 0
	for _, f := range folds {
		for _, item := range m.items[pos:f.Start] {
			visible = append(visible, item)
		}
		s := m.fold.summaries[f.Key]
		if s == nil {
			s = chat.NewTurnSummaryItem(m.com.Styles, f.Key)
		}
		summaries[f.Key] = s
		visible = m.layoutTurn(visible, f, s)
		pos = f.End
	}
	for _, item := range m.items[pos:] {
		visible = append(visible, item)
	}
	m.fold.summaries = summaries
	return visible
}

// layoutTurn appends turn f's visible items, with s as its summary line. A
// silent wake shows only the line, which heads its items when open, so
// they open below it.
func (m *Chat) layoutTurn(visible []list.Item, f chat.TurnFold, s *chat.TurnSummaryItem) []list.Item {
	expanded := m.chosenOpen(f.Key) || m.fold.autoExpanded[f.Key]
	from, to := f.FoldedRange()
	var footer chat.MessageItem
	rest := f.ReplyEnd
	if f.Footer {
		footer = m.items[f.ReplyEnd]
		m.fold.hiddenBy[footer] = s
		rest++
	}
	s.SetTurn(slices.Clone(m.items[from:to]), slices.Clone(m.items[f.Start:f.End]), footer, expanded)
	span := foldSpan{first: m.items[from]}
	if f.Silent {
		visible = append(visible, s)
	} else {
		span.reply = m.items[f.Reply]
		visible = append(visible, m.items[f.Start])
	}
	m.fold.spans[f.Key] = span
	m.fold.wasOpen[f.Key] = expanded

	for _, item := range m.items[from:to] {
		m.fold.folded[item] = true
		if expanded {
			visible = append(visible, item)
		} else {
			m.fold.hiddenBy[item] = s
		}
	}
	if f.Silent {
		return visible
	}
	for _, item := range m.items[f.Reply:f.ReplyEnd] {
		visible = append(visible, item)
	}
	visible = append(visible, s)
	for _, item := range m.items[rest:f.End] {
		visible = append(visible, item)
	}
	return visible
}

// setVisible hands the list visible, keeping the view where the reader
// left it. It follows the bottom when the view follows it. Otherwise the
// top item keeps its row, or a toggled summary line keeps its own; the
// selection stays on its item. An item that is now hidden falls back to
// the summary line it is behind, or the nearest item still shown.
func (m *Chat) setVisible(visible []list.Item, toggled *chat.TurnSummaryItem) {
	// A toggle always changes what shows, so it never stops here.
	if m.listShows(visible) {
		return
	}
	old := make([]list.Item, m.list.Len())
	for i := range old {
		old[i] = m.list.ItemAt(i)
	}
	selIdx := m.list.Selected()
	topIdx, topLine := m.list.ScrollPosition()
	toggledRow := 0
	if toggled != nil {
		toggledRow = m.list.ItemRow(m.indexInList(toggled))
	}

	m.list.SetItems(visible...)
	index := make(map[list.Item]int, len(visible))
	for i, item := range visible {
		index[item] = i
	}
	sel, _ := m.mapItem(old, selIdx, index)
	m.list.SetSelected(sel)
	m.remapMouse(old, index)
	switch {
	case m.follow:
		m.list.ScrollToBottom()
	case toggled != nil:
		m.keepToggledRow(toggled, toggledRow, index)
	default:
		top, exact := m.mapItem(old, topIdx, index)
		if !exact {
			topLine = 0
		}
		m.list.SetScrollPosition(max(top, 0), topLine)
	}
}

// remapMouse moves a mouse selection's ends to their items' new indices,
// and drops the selection when either end is no longer shown.
func (m *Chat) remapMouse(old []list.Item, index map[list.Item]int) {
	if m.mouseDownItem < 0 {
		return
	}
	down, downShown := m.mapItem(old, m.mouseDownItem, index)
	drag, dragShown := m.mapItem(old, m.mouseDragItem, index)
	if !downShown || !dragShown {
		m.ClearMouse()
		return
	}
	m.mouseDownItem, m.mouseDragItem = down, drag
}

// listShows reports whether the list already holds exactly visible.
func (m *Chat) listShows(visible []list.Item) bool {
	if m.list.Len() != len(visible) {
		return false
	}
	for i, item := range visible {
		if m.list.ItemAt(i) != item {
			return false
		}
	}
	return true
}

// mapItem finds old[idx] in the new layout: itself, what replaced it, the
// summary line it is now behind, or the nearest item before (then after)
// it that is still shown. exact reports it found the item itself. It's -1
// when idx is out of range or nothing near it is shown.
func (m *Chat) mapItem(old []list.Item, idx int, index map[list.Item]int) (newIdx int, exact bool) {
	if idx >= 0 && idx < len(old) {
		if i, ok := index[old[idx]]; ok {
			return i, true
		}
		if i, ok := m.nearestShown(old, idx, index); ok {
			return i, false
		}
	}
	return -1, false
}

// nearestShown is where old[idx], no longer shown itself, went: what
// replaced it, the summary line it is behind, or the nearest item before
// (then after) it still shown.
func (m *Chat) nearestShown(old []list.Item, idx int, index map[list.Item]int) (int, bool) {
	if i, ok := index[m.fold.replaced[old[idx]]]; ok {
		return i, true
	}
	if mi, ok := old[idx].(chat.MessageItem); ok {
		if i, ok := index[m.fold.hiddenBy[mi]]; ok {
			return i, true
		}
	}
	for _, item := range slices.Backward(old[:idx]) {
		if i, ok := index[item]; ok {
			return i, true
		}
	}
	for _, item := range old[idx+1:] {
		if i, ok := index[item]; ok {
			return i, true
		}
	}
	return 0, false
}

// keepToggledRow puts the toggled summary line back on row. When that
// leaves the whole expanded block above the view, as under a reply taller
// than the screen, it scrolls the block's first item to the top instead.
func (m *Chat) keepToggledRow(s *chat.TurnSummaryItem, row int, index map[list.Item]int) {
	m.list.SetScrollPosition(index[s], -row)
	if !s.Expanded() {
		return
	}
	span := m.fold.spans[s.Key()]
	reply, ok := index[span.reply]
	if ok && m.list.ItemRow(reply)-m.list.Gap() <= 0 {
		m.list.SetScrollPosition(index[span.first], 0)
	}
}

// toggleTurn opens or closes the turn behind summary line s, as the user
// asked, keeping the line on its row.
func (m *Chat) toggleTurn(s *chat.TurnSummaryItem) {
	key := s.Key()
	delete(m.fold.autoExpanded, key)
	m.fold.userOpen[key] = !s.Expanded()
	m.applyFold(s, false)
}

// listIndex is the list index showing the chat's item at idx, opening its
// turn for the reader first when it is folded away. A footer a summary
// line shows maps to the line.
func (m *Chat) listIndex(idx int) int {
	if idx < 0 || idx >= len(m.items) {
		return -1
	}
	item := m.items[idx]
	if s := m.fold.hiddenBy[item]; s != nil {
		if s.Footer() == item {
			return m.indexInList(s)
		}
		m.fold.autoExpanded[s.Key()] = true
		m.applyFold(nil, false)
	}
	return m.indexInList(item)
}

// listIndexOfID is the list index showing the item with id, a summary
// line's included, opening a folded item's turn first, or -1.
func (m *Chat) listIndexOfID(id string) int {
	if key, ok := chat.TurnKeyOfSummaryID(id); ok {
		return m.indexInList(m.fold.summaries[key])
	}
	if i, ok := m.idInxMap[id]; ok {
		return m.listIndex(i)
	}
	return -1
}

// indexInList is item's index in the list, or -1.
func (m *Chat) indexInList(item list.Item) int {
	for i := range m.list.Len() {
		if m.list.ItemAt(i) == item {
			return i
		}
	}
	return -1
}

// refoldForReader lays the chat out again when a turn is open for the
// reader, since scrolling may have ended the reason it is.
func (m *Chat) refoldForReader() {
	if len(m.fold.autoExpanded) == 0 {
		return
	}
	m.applyFold(nil, false)
}
