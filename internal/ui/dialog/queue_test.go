package dialog

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func newTestQueue(view QueueView) *Queue {
	s := styles.TokyoNight()
	return NewQueue(&common.Common{Styles: &s}, view)
}

func testQueueView() QueueView {
	return QueueView{
		Queued: []agent.QueuedItem{
			{ID: "q1", Input: agent.QueuedInput{Text: "one"}},
			{ID: "q2", Input: agent.QueuedInput{Text: "two"}},
		},
		Parked: []agent.QueuedInput{{Text: "later"}},
	}
}

func runeKey(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

func TestQueueKeysActOnTheSelectedItem(t *testing.T) {
	t.Parallel()

	down := tea.KeyPressMsg{Code: tea.KeyDown}
	tests := map[string]struct {
		keys []tea.KeyPressMsg
		want Action
	}{
		"enter edits the first queued item": {keys: []tea.KeyPressMsg{enterKey()}, want: ActionQueueEdit{Ref: QueueRef{ID: "q1"}}},
		"d deletes the second":              {keys: []tea.KeyPressMsg{down, runeKey('d')}, want: ActionQueueDelete{Ref: QueueRef{ID: "q2"}}},
		"K moves the second up":             {keys: []tea.KeyPressMsg{down, runeKey('K')}, want: ActionQueueMove{ID: "q2", Delta: -1}},
		"J moves the first down":            {keys: []tea.KeyPressMsg{runeKey('J')}, want: ActionQueueMove{ID: "q1", Delta: 1}},
		"p parks a queued item":             {keys: []tea.KeyPressMsg{runeKey('p')}, want: ActionQueuePark{ID: "q1"}},
		"s sends a parked item":             {keys: []tea.KeyPressMsg{down, down, runeKey('s')}, want: ActionQueueSendParked{Index: 0}},
		"p on a parked item does nothing":   {keys: []tea.KeyPressMsg{down, down, runeKey('p')}, want: nil},
		"s on a queued item does nothing":   {keys: []tea.KeyPressMsg{runeKey('s')}, want: nil},
		"enter edits a parked item":         {keys: []tea.KeyPressMsg{down, down, enterKey()}, want: ActionQueueEdit{Ref: QueueRef{Parked: true, Index: 0}}},
		"d then y deletes a parked item":    {keys: []tea.KeyPressMsg{down, down, runeKey('d'), runeKey('y')}, want: ActionQueueDelete{Ref: QueueRef{Parked: true, Index: 0}}},
		"moving a parked item does nothing": {keys: []tea.KeyPressMsg{down, down, runeKey('K')}, want: nil},
		"space toggles the pause":           {keys: []tea.KeyPressMsg{{Code: tea.KeySpace, Text: " "}}, want: ActionQueueSetPaused{Paused: true}},
		"esc closes":                        {keys: []tea.KeyPressMsg{escKey()}, want: ActionQueueClose{}},
		"down wraps to the top":             {keys: []tea.KeyPressMsg{down, down, down, enterKey()}, want: ActionQueueEdit{Ref: QueueRef{ID: "q1"}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newTestQueue(testQueueView())
			var got Action
			for _, k := range tc.keys {
				got = q.HandleMsg(k)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestQueueSelectionFollowsAMovedItem(t *testing.T) {
	t.Parallel()

	q := newTestQueue(testQueueView())
	q.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	view := testQueueView()
	view.Queued[0], view.Queued[1] = view.Queued[1], view.Queued[0]
	q.SetView(view)
	require.Equal(t, ActionQueueEdit{Ref: QueueRef{ID: "q2"}}, q.HandleMsg(enterKey()))
}

func TestQueueSelectionStaysInRangeWhenItemsGo(t *testing.T) {
	t.Parallel()

	q := newTestQueue(testQueueView())
	for range 2 {
		q.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	q.SetView(QueueView{Queued: testQueueView().Queued[:1]})
	require.Equal(t, ActionQueueEdit{Ref: QueueRef{ID: "q1"}}, q.HandleMsg(enterKey()))

	q.SetView(QueueView{})
	require.Nil(t, q.HandleMsg(enterKey()))
}

func TestQueueLines(t *testing.T) {
	t.Parallel()

	view := testQueueView()
	view.Paused = true
	view.Queued[1].Input.Text = "two\nlines"
	q := newTestQueue(view)
	require.Equal(t, []string{
		"Queued (paused)",
		"> one",
		"  two lines",
		"",
		"Parked",
		"  later",
	}, rowTexts(q.rows(40)))

	require.Equal(t, []string{"Queued", "  Nothing queued"}, rowTexts(newTestQueue(QueueView{}).rows(40)))
}

func TestQueueSelectionStaysOnAParkedItemAsTheQueueGrows(t *testing.T) {
	t.Parallel()

	view := testQueueView()
	view.Parked = append(view.Parked, agent.QueuedInput{Text: "later two"})
	q := newTestQueue(view)
	for range 3 {
		q.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	view.Queued = append(view.Queued, agent.QueuedItem{ID: "q3", Input: agent.QueuedInput{Text: "three"}})
	q.SetView(view)
	require.Equal(t, ActionQueueEdit{Ref: QueueRef{Parked: true, Index: 1}}, q.HandleMsg(enterKey()))
}

func TestQueueClearAsksFirst(t *testing.T) {
	t.Parallel()

	q := newTestQueue(testQueueView())
	require.Nil(t, q.HandleMsg(runeKey('C')))
	require.Contains(t, rowTexts(q.rows(40))[0], "Clear 2 queued prompts? y/n")
	require.Nil(t, q.HandleMsg(runeKey('n')), "n cancels")
	require.Equal(t, "Queued", rowTexts(q.rows(40))[0])
	q.HandleMsg(runeKey('C'))
	require.Equal(t, ActionQueueClear{}, q.HandleMsg(runeKey('y')))
}

func TestQueueClearDoesNothingWithNothingQueued(t *testing.T) {
	t.Parallel()

	q := newTestQueue(QueueView{Parked: []agent.QueuedInput{{Text: "later"}}})
	require.Nil(t, q.HandleMsg(runeKey('C')))
	require.Nil(t, q.HandleMsg(runeKey('y')))
}

func rowTexts(rows []queueRow) []string {
	var texts []string
	for _, row := range rows {
		texts = append(texts, row.text)
	}
	return texts
}

func TestQueueSpaceAsksForTheOppositeOfWhatItShows(t *testing.T) {
	t.Parallel()

	view := testQueueView()
	view.Paused = true
	q := newTestQueue(view)
	require.Equal(t, ActionQueueSetPaused{Paused: false}, q.HandleMsg(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}))
}

func TestVisibleRowsKeepTheSelectionInView(t *testing.T) {
	t.Parallel()

	var rows []queueRow
	for i := range 20 {
		row := queueRow{text: fmt.Sprint(i)}
		if i == 15 {
			row.kind = queueRowSelected
		}
		rows = append(rows, row)
	}
	got := visibleRows(rows, 6)
	require.Len(t, got, 6)
	require.Equal(t, "  ↑ 13 more", got[0].text)
	require.Contains(t, rowTexts(got), "15")
	require.Equal(t, "  ↓ 3 more", got[5].text)
	require.Len(t, visibleRows(rows[:4], 6), 4, "short lists aren't cut")
}

func TestQueueDeletingAParkedItemAsksFirst(t *testing.T) {
	t.Parallel()

	q := newTestQueue(testQueueView())
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	q.HandleMsg(down)
	q.HandleMsg(down)
	require.Nil(t, q.HandleMsg(runeKey('d')))
	require.Equal(t, "Delete this parked prompt? y/n", rowTexts(q.rows(40))[0])
	require.Equal(t, ActionQueueDelete{Ref: QueueRef{Parked: true}}, q.HandleMsg(runeKey('y')))
}

func TestQueueClearConfirmationEndsWhenNothingIsLeftToClear(t *testing.T) {
	t.Parallel()

	q := newTestQueue(testQueueView())
	q.AskClear()
	require.Contains(t, rowTexts(q.rows(40))[0], "Clear 2")
	q.SetView(QueueView{Parked: testQueueView().Parked})
	require.Equal(t, "Queued", rowTexts(q.rows(40))[0])
	require.Nil(t, q.HandleMsg(runeKey('y')))
}

func TestQueueSaysAResumedQueueStartsWhenClosed(t *testing.T) {
	t.Parallel()

	view := testQueueView()
	view.HeldByDialog = true
	require.Equal(t, "Queued (starts when closed)", rowTexts(newTestQueue(view).rows(40))[0])
}

func TestQueuePauseKeyNeedsSomethingQueued(t *testing.T) {
	t.Parallel()

	q := newTestQueue(QueueView{Parked: testQueueView().Parked})
	require.Nil(t, q.HandleMsg(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}))
}

func TestQueueRowsSayWhatAnItemCarries(t *testing.T) {
	t.Parallel()

	q := newTestQueue(QueueView{Queued: []agent.QueuedItem{{ID: "q1", Input: agent.QueuedInput{
		Text:        "look",
		Attachments: []message.Attachment{{FileName: "a.png"}, {FileName: "b.png"}},
		Skills:      []string{"go-style"},
	}}}})
	require.Equal(t, "> look (+2 files, 1 skill)", rowTexts(q.rows(60))[1])
}

func TestQueueParkedDeleteQuestionSurvivesARefresh(t *testing.T) {
	t.Parallel()

	q := newTestQueue(testQueueView())
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	q.HandleMsg(down)
	q.HandleMsg(down)
	q.HandleMsg(runeKey('d'))
	q.SetView(testQueueView())
	require.Equal(t, ActionQueueDelete{Ref: QueueRef{Parked: true}}, q.HandleMsg(runeKey('y')))
}

func TestQueueDeleteQuestionSurvivesTheQueueEmptying(t *testing.T) {
	t.Parallel()

	q := newTestQueue(testQueueView())
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	q.HandleMsg(down)
	q.HandleMsg(down)
	q.HandleMsg(runeKey('d'))
	q.SetView(QueueView{Parked: testQueueView().Parked})
	require.Equal(t, ActionQueueDelete{Ref: QueueRef{Parked: true}}, q.HandleMsg(runeKey('y')))
}

func TestQueueDeleteQuestionEndsWhenItsParkedRowChanges(t *testing.T) {
	t.Parallel()

	tests := map[string]QueueView{
		"the parked prompt is gone":     {Queued: testQueueView().Queued},
		"another prompt took its place": {Queued: testQueueView().Queued, Parked: []agent.QueuedInput{{Text: "other"}}},
	}
	for name, view := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newTestQueue(testQueueView())
			down := tea.KeyPressMsg{Code: tea.KeyDown}
			q.HandleMsg(down)
			q.HandleMsg(down)
			q.HandleMsg(runeKey('d'))
			q.SetView(view)
			require.Equal(t, "Queued", rowTexts(q.rows(40))[0])
			require.Nil(t, q.HandleMsg(runeKey('y')))
		})
	}
}

func TestQueueUpWrapsToTheLastRow(t *testing.T) {
	t.Parallel()

	q := newTestQueue(testQueueView())
	require.Nil(t, q.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp}))
	require.Equal(t, ActionQueueEdit{Ref: QueueRef{Parked: true, Index: 0}}, q.HandleMsg(enterKey()))
	q.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, ActionQueueEdit{Ref: QueueRef{ID: "q2"}}, q.HandleMsg(enterKey()))
}

func TestQueueArrowsDoNothingWhenEmpty(t *testing.T) {
	t.Parallel()

	tests := map[string]tea.KeyPressMsg{
		"up":   {Code: tea.KeyUp},
		"down": {Code: tea.KeyDown},
	}
	for name, k := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newTestQueue(QueueView{})
			require.Nil(t, q.HandleMsg(k))
			require.Nil(t, q.HandleMsg(enterKey()))
		})
	}
}

func TestQueueRowSaysWhatAnItemWithoutTextCarries(t *testing.T) {
	t.Parallel()

	q := newTestQueue(QueueView{Queued: []agent.QueuedItem{{ID: "q1", Input: agent.QueuedInput{
		Attachments: []message.Attachment{{FileName: "a.png"}},
	}}}})
	require.Equal(t, "> (1 file)", rowTexts(q.rows(60))[1])
}

func TestQueueHighlightsTheSelectedParkedRow(t *testing.T) {
	t.Parallel()

	view := testQueueView()
	view.Parked = append(view.Parked, agent.QueuedInput{Text: "later two"})
	q := newTestQueue(view)
	for range 3 {
		q.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	require.Equal(t, []string{"  one", "  two", "", "Parked", "  later", "> later two"}, rowTexts(q.rows(40))[1:])
}

func TestVisibleRowsCutsOnlyWhatDoesNotFit(t *testing.T) {
	t.Parallel()

	var rows []queueRow
	for i := range 6 {
		rows = append(rows, queueRow{text: fmt.Sprint(i)})
	}
	want := []string{"0", "1", "2", "3", "4", "5"}
	require.Equal(t, want, rowTexts(visibleRows(rows, 6)), "rows that exactly fit aren't cut")
	require.Equal(t, want, rowTexts(visibleRows(rows, 0)), "no height means no limit")
}

func TestVisibleRowsShowTheLastRowsWhenTheSelectionIsLast(t *testing.T) {
	t.Parallel()

	var rows []queueRow
	for i := range 20 {
		rows = append(rows, queueRow{text: fmt.Sprint(i)})
	}
	rows[19].kind = queueRowSelected
	require.Equal(t, []string{"  ↑ 16 more", "16", "17", "18", "19", "  ↓ 0 more"}, rowTexts(visibleRows(rows, 6)))
}

func TestQueueHelpFollowsTheSelectionAndState(t *testing.T) {
	t.Parallel()

	paused := testQueueView()
	paused.Paused = true
	tests := map[string]struct {
		view    QueueView
		prepare func(q *Queue)
		want    []string
	}{
		"a queued row":            {view: testQueueView(), want: []string{"edit", "del", "move", "park", "pause", "clear"}},
		"a paused queue":          {view: paused, want: []string{"edit", "del", "move", "park", "resume", "clear"}},
		"a parked row":            {view: testQueueView(), prepare: func(q *Queue) { q.selected = 2 }, want: []string{"edit", "del", "", "send", "pause", "clear"}},
		"nothing queued":          {view: QueueView{Parked: testQueueView().Parked}, want: []string{"edit", "del", "", "send", "", "clear"}},
		"a question waiting on y": {view: testQueueView(), prepare: (*Queue).AskClear, want: []string{"clear", "keep"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newTestQueue(tc.view)
			if tc.prepare != nil {
				tc.prepare(q)
			}
			require.Equal(t, tc.want, helpKeys(q.ShortHelp()))
		})
	}
}

func longQueueView() QueueView {
	var view QueueView
	for i := range 20 {
		view.Queued = append(view.Queued, agent.QueuedItem{
			ID:    fmt.Sprint(i),
			Input: agent.QueuedInput{Text: fmt.Sprintf("prompt %d %s", i, strings.Repeat("x", 60))},
		})
	}
	return view
}

// drawnQueue draws q in a 40x20 area and returns the dialog's rows, borders
// trimmed.
func drawnQueue(t *testing.T, q *Queue) []string {
	t.Helper()
	scr := uv.NewScreenBuffer(mouseScreenW, mouseScreenH)
	q.Draw(scr, uv.Rect(10, 5, 40, 20))
	_, top := findOnScreen(t, scr, "╭")
	var lines []string
	for y := top; y < mouseScreenH; y++ {
		row, _ := screenRow(scr, y)
		row = strings.TrimSpace(row)
		lines = append(lines, row)
		if strings.HasPrefix(row, "╰") {
			break
		}
	}
	return lines
}

func TestQueueDrawFitsTheAreaAndScrolls(t *testing.T) {
	t.Parallel()

	lines := drawnQueue(t, newTestQueue(longQueueView()))
	require.Len(t, lines, 20, "the dialog fills the area's height")
	require.Len(t, []rune(lines[0]), 38, "the dialog is the area's width less its border")
	require.Equal(t, "│   ↑ 0 more                         │", lines[2])
	require.Equal(t, "│ Queued                             │", lines[3])
	require.Equal(t, "│ > prompt 0 xxxxxxxxxxxxxxxxxxxxxx… │", lines[4], "a long prompt is cut to the dialog's width")
	require.Equal(t, "│   prompt 12 xxxxxxxxxxxxxxxxxxxxx… │", lines[16])
	require.Equal(t, "│   ↓ 7 more                         │", lines[17])
	require.Equal(t, "│ enter edit • d del • K/J move …    │", lines[18])
}

func TestQueueDrawLeavesRoomForAPaddedTitle(t *testing.T) {
	t.Parallel()

	s := styles.TokyoNight()
	s.Dialog.Title = s.Dialog.Title.PaddingBottom(1)
	lines := drawnQueue(t, NewQueue(&common.Common{Styles: &s}, longQueueView()))
	require.Len(t, lines, 20)
	require.Equal(t, "│   ↓ 8 more                         │", lines[17])
}
