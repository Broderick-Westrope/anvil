package dialog

import (
	"fmt"
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
)

func testLeadRows() []LeadRow {
	return []LeadRow{
		{SessionID: "a", Group: "needs you", Glyph: "?", Plain: "?", Title: "Fix HERDR env leak", Handle: "fix-herdr-env-leak", Status: "needs you for 2m · $1.20", Question: "Which branch should I push to?", Note: "+1 more"},
		{SessionID: "b", Group: "working", Glyph: "●", Plain: "●", Title: "Tidy the docs", Handle: "tidy-the-docs", Status: "working for 4m", Tool: "on bash", WithChief: "Rename the file?", Viewed: true},
		{SessionID: "c", Group: "working", Glyph: "●", Plain: "●", Title: "Bump deps", Handle: "bump-deps", Status: "working for 1m"},
	}
}

func newTestLeads(rows []LeadRow, main image.Rectangle) *Leads {
	s := styles.TokyoNight()
	return NewLeads(&common.Common{Styles: &s}, rows, func() image.Rectangle { return main })
}

func drawLeads(t *testing.T, d *Leads, w, h int) []string {
	t.Helper()
	scr := uv.NewScreenBuffer(w, h)
	d.Draw(scr, image.Rect(0, 0, w, h))
	return strings.Split(ansi.Strip(scr.Render()), "\n")
}

func TestLeadsPanelSitsAgainstTheMainAreasRightEdge(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		main      image.Rectangle
		wantWidth int
	}{
		"wide main area":         {main: image.Rect(0, 1, 150, 30), wantWidth: 44},
		"medium main area":       {main: image.Rect(0, 1, 100, 30), wantWidth: 33},
		"a third is the minimum": {main: image.Rect(0, 1, 90, 30), wantWidth: 30},
		"narrow main area":       {main: image.Rect(0, 1, 80, 30), wantWidth: 80},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := leadsPanelRect(tc.main)

			require.Equal(t, tc.main.Max.X, got.Max.X)
			require.Equal(t, tc.wantWidth, got.Dx())
			require.Equal(t, tc.main.Min.Y, got.Min.Y)
			require.Equal(t, tc.main.Max.Y, got.Max.Y)
		})
	}
}

func TestLeadsPanelDrawsInsideTheMainArea(t *testing.T) {
	t.Parallel()
	d := newTestLeads(testLeadRows(), image.Rect(0, 2, 120, 25))

	lines := drawLeads(t, d, 160, 30)

	for i, line := range lines {
		if i < 2 || i >= 25 {
			require.Empty(t, strings.TrimSpace(line), "row %d is outside the main area", i)
			continue
		}
		require.Empty(t, strings.TrimSpace(ansi.Cut(line, 0, 120-40)), "row %d left of the panel", i)
	}
	view := strings.Join(lines, "\n")
	require.Contains(t, view, "NEEDS YOU 1")
	require.Contains(t, view, "WORKING 2")
	require.Contains(t, view, "Which branch should I")
	require.Contains(t, view, "+1 more")
	require.Contains(t, view, "with chief: Rename the")
	require.Contains(t, view, "on bash")
	require.Contains(t, view, "› ● Tidy the docs", "the lead on screen is marked")
	require.Less(t, strings.Index(view, "NEEDS YOU"), strings.Index(view, "WORKING"))
}

func TestLeadsPanelKeys(t *testing.T) {
	t.Parallel()
	key := func(s string) tea.KeyPressMsg {
		switch s {
		case "down":
			return tea.KeyPressMsg{Code: tea.KeyDown}
		case "up":
			return tea.KeyPressMsg{Code: tea.KeyUp}
		case "enter":
			return tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			return tea.KeyPressMsg{Code: tea.KeyEscape}
		case "ctrl+x":
			return tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl}
		case "ctrl+u":
			return tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}
		case "backspace":
			return tea.KeyPressMsg{Code: tea.KeyBackspace}
		case "shift+b":
			return tea.KeyPressMsg{Code: 'b', ShiftedCode: 'B', Text: "B", Mod: tea.ModShift}
		case "alt+z":
			return tea.KeyPressMsg{Code: 'z', Text: "z", Mod: tea.ModAlt}
		}
		return tea.KeyPressMsg{Code: rune(s[0]), Text: s}
	}
	tests := map[string]struct {
		keys []string
		want Action
	}{
		"enter opens the first":     {keys: []string{"enter"}, want: ActionOpenLead{SessionID: "a", Title: "Fix HERDR env leak"}},
		"down then enter":           {keys: []string{"down", "enter"}, want: ActionOpenLead{SessionID: "b", Title: "Tidy the docs"}},
		"j moves with no filter":    {keys: []string{"j", "j", "enter"}, want: ActionOpenLead{SessionID: "c", Title: "Bump deps"}},
		"up wraps":                  {keys: []string{"up", "enter"}, want: ActionOpenLead{SessionID: "c", Title: "Bump deps"}},
		"typing filters":            {keys: []string{"b", "u", "m", "p", "enter"}, want: ActionOpenLead{SessionID: "c", Title: "Bump deps"}},
		"filter matches a question": {keys: []string{"b", "r", "a", "n", "c", "h", "enter"}, want: ActionOpenLead{SessionID: "a", Title: "Fix HERDR env leak"}},
		"esc closes":                {keys: []string{"esc"}, want: ActionClose{}},
		"esc clears a filter first": {keys: []string{"z", "esc"}, want: nil},
		"esc twice with a filter":   {keys: []string{"z", "esc", "esc"}, want: ActionClose{}},
		"ctrl+x closes":             {keys: []string{"ctrl+x"}, want: ActionClose{}},
		"no match opens nothing":    {keys: []string{"z", "enter"}, want: nil},
		"j types once filtering":    {keys: []string{"b", "j", "enter"}, want: nil},
		"k moves with no filter":    {keys: []string{"k", "enter"}, want: ActionOpenLead{SessionID: "c", Title: "Bump deps"}},
		"k types once filtering":    {keys: []string{"b", "k", "enter"}, want: nil},
		"backspace drops a rune":    {keys: []string{"b", "z", "backspace", "down", "enter"}, want: ActionOpenLead{SessionID: "c", Title: "Bump deps"}},
		"backspace with no filter":  {keys: []string{"backspace", "enter"}, want: ActionOpenLead{SessionID: "a", Title: "Fix HERDR env leak"}},
		"ctrl+u clears the filter":  {keys: []string{"b", "z", "ctrl+u", "down", "enter"}, want: ActionOpenLead{SessionID: "b", Title: "Tidy the docs"}},
		"shifted text types":        {keys: []string{"shift+b", "u", "m", "p", "enter"}, want: ActionOpenLead{SessionID: "c", Title: "Bump deps"}},
		"alt text doesn't type":     {keys: []string{"alt+z", "enter"}, want: ActionOpenLead{SessionID: "a", Title: "Fix HERDR env leak"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newTestLeads(testLeadRows(), image.Rect(0, 0, 120, 30))
			var got Action
			for _, k := range tc.keys {
				got = d.HandleMsg(key(k))
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestLeadsPanelKeepsItsSelectionAcrossRefreshes(t *testing.T) {
	t.Parallel()
	d := newTestLeads(testLeadRows(), image.Rect(0, 0, 120, 30))
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, "b", d.Selected())

	rows := testLeadRows()
	rows[0], rows[1] = rows[1], rows[0]
	d.SetRows(rows)
	require.Equal(t, "b", d.Selected(), "selection follows the session, not the position")

	d.SetRows(rows[2:])
	require.Equal(t, "c", d.Selected(), "a lead that's gone hands the selection to the first")
}

func TestLeadsPanelHighlightsTheWholeFocusedRow(t *testing.T) {
	t.Parallel()
	d := newTestLeads(testLeadRows(), image.Rect(0, 0, 120, 30))
	scr := uv.NewScreenBuffer(120, 30)
	d.Draw(scr, image.Rect(0, 0, 120, 30))

	sel := d.com.Styles.Dialog.SelectedItem.GetBackground()
	require.NotNil(t, sel)
	var row int
	for y := range 30 {
		line := ansi.Strip(scr.Line(y).Render())
		if strings.Contains(line, "Fix HERDR env leak") {
			row = y
		}
	}
	rect := leadsPanelRect(image.Rect(0, 0, 120, 30))
	frame := d.com.Styles.Dialog.View
	left := rect.Min.X + frame.GetBorderLeftSize() + frame.GetPaddingLeft()
	right := rect.Max.X - frame.GetBorderRightSize() - frame.GetPaddingRight() - 1
	for _, x := range []int{left, right} {
		cell := scr.CellAt(x, row)
		require.NotNil(t, cell)
		require.Equal(t, sel, cell.Style.Bg, "column %d of the focused row is highlighted", x)
	}
}

func TestLeadsPanelClicks(t *testing.T) {
	t.Parallel()
	main := image.Rect(10, 3, 110, 33)
	rect := leadsPanelRect(main)
	padded := func(s *styles.Styles) { s.Dialog.View = s.Dialog.View.Padding(2, 0, 0, 0) }
	tests := map[string]struct {
		frame  func(*styles.Styles)
		text   string
		x      func(found int) int
		button tea.MouseButton
		want   Action
	}{
		"a lead's title opens it":     {text: "Tidy the docs", want: ActionOpenLead{SessionID: "b", Title: "Tidy the docs"}},
		"a lead's last line opens it": {text: "on bash", want: ActionOpenLead{SessionID: "b", Title: "Tidy the docs"}},
		"in a padded frame":           {frame: padded, text: "Tidy the docs", want: ActionOpenLead{SessionID: "b", Title: "Tidy the docs"}},
		"the panel's left edge":       {text: "Bump deps", x: func(int) int { return rect.Min.X }, want: ActionOpenLead{SessionID: "c", Title: "Bump deps"}},
		"the panel's right edge":      {text: "Bump deps", x: func(int) int { return rect.Max.X - 1 }, want: ActionOpenLead{SessionID: "c", Title: "Bump deps"}},
		"left of the panel":           {text: "Bump deps", x: func(int) int { return rect.Min.X - 1 }},
		"right of the panel":          {text: "Bump deps", x: func(int) int { return rect.Max.X }},
		"a right click":               {text: "Bump deps", button: tea.MouseRight},
		"a group header":              {text: "WORKING 2"},
		"the footer":                  {text: "enter open"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := styles.TokyoNight()
			if tc.frame != nil {
				tc.frame(&s)
			}
			d := NewLeads(&common.Common{Styles: &s}, testLeadRows(), func() image.Rectangle { return main })
			x, y := findOnScreen(t, drawMouseDialog(d), tc.text)
			if tc.x != nil {
				x = tc.x(x)
			}
			button := tea.MouseLeft
			if tc.button != 0 {
				button = tc.button
			}

			got := d.HandleMsg(tea.MouseClickMsg{X: x, Y: y, Button: button})

			require.Equal(t, tc.want, got)
			if tc.want == nil {
				require.Equal(t, "a", d.Selected(), "a click that opens nothing keeps the selection")
			}
		})
	}
}

func TestLeadsPanelClickOnTheTopBodyLineOfAScrolledList(t *testing.T) {
	t.Parallel()
	d := newTestLeads(testLeadRows(), image.Rect(0, 0, 120, 8))
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	x, y := findOnScreen(t, drawMouseDialog(d), "on bash")
	_, header := findOnScreen(t, drawMouseDialog(d), "Leads")
	require.Equal(t, header+2, y, "the scrolled list starts at b's last line")

	got := d.HandleMsg(leftClick(x, y))

	require.Equal(t, ActionOpenLead{SessionID: "b", Title: "Tidy the docs"}, got)
	x, y = findOnScreen(t, drawMouseDialog(d), "enter open")
	require.Nil(t, d.HandleMsg(leftClick(x, y)), "the footer under a full list opens nothing")
}

func TestLeadsPanelDrawsNothingInATinyArea(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		w, h     int
		wantDraw bool
	}{
		"the smallest it draws in": {w: 6, h: 5, wantDraw: true},
		"one column too narrow":    {w: 5, h: 30},
		"one row too short":        {w: 120, h: 4},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newTestLeads(testLeadRows(), image.Rect(0, 0, tc.w, tc.h))

			view := strings.Join(drawLeads(t, d, 120, 40), "")

			require.Equal(t, tc.wantDraw, strings.TrimSpace(view) != "")
		})
	}
}

func TestLeadsPanelScrollsToKeepTheFocusedLeadInView(t *testing.T) {
	t.Parallel()
	var rows []LeadRow
	for i := range 8 {
		rows = append(rows, LeadRow{SessionID: fmt.Sprintf("l%d", i), Group: "working", Title: fmt.Sprintf("Lead %d", i), Handle: fmt.Sprintf("lead-%d", i)})
	}
	main := image.Rect(0, 0, 120, 11)
	s := styles.TokyoNight()
	d := NewLeads(&common.Common{Styles: &s}, rows, func() image.Rectangle { return main })
	press := func(code rune, times int) string {
		for range times {
			d.HandleMsg(tea.KeyPressMsg{Code: code})
		}
		return strings.Join(drawLeads(t, d, 120, 40), "\n")
	}

	view := press(tea.KeyDown, 5)
	require.Contains(t, view, "Lead 3")
	require.Contains(t, view, "Lead 5")
	require.NotContains(t, view, "Lead 2")
	require.NotContains(t, view, "Lead 6")

	view = press(tea.KeyUp, 1)
	require.Contains(t, view, "Lead 3")
	require.Contains(t, view, "Lead 5", "a lead already in view doesn't scroll")

	view = press(tea.KeyUp, 4)
	require.Contains(t, view, "WORKING 8", "the first lead brings its group header")
	require.NotContains(t, view, "Lead 3")

	press(tea.KeyUp, 1)
	main = image.Rect(0, 0, 120, 40)
	view = press(tea.KeyDown, 0)
	require.Contains(t, view, "WORKING 8", "a taller panel shows the whole list")
	require.Contains(t, view, "Lead 7")
}

func TestLeadsPanelScrollsToAGroupsFirstLeadWithItsHeader(t *testing.T) {
	t.Parallel()
	d := newTestLeads(testLeadRows(), image.Rect(0, 0, 120, 8))
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	require.NotContains(t, strings.Join(drawLeads(t, d, 120, 40), "\n"), "WORKING 2")

	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	view := strings.Join(drawLeads(t, d, 120, 40), "\n")

	require.Contains(t, view, "WORKING 2")
	require.Contains(t, view, "Tidy the docs")
}

func TestLeadsPanelRendering(t *testing.T) {
	t.Parallel()
	rows := append(testLeadRows(),
		LeadRow{SessionID: "d", Group: "done", Glyph: "✓", Plain: "✓", Title: "Ship the release notes", Handle: "ship-notes", Question: "Should the notes mention the new leads panel too?"},
		LeadRow{SessionID: "e", Group: "done", Glyph: "✓", Plain: "✓", Title: "Retire the old flag", Handle: "retire-flag", Status: "done 3m ago", Question: "The flag is still read by two services and the nightly job, so removing it now breaks them. Keep it?", Note: "chief proposes: keep it"},
	)
	states := map[string]struct {
		rows []LeadRow
		keys string
	}{
		"leads":    {rows: rows},
		"filtered": {rows: rows, keys: "flag"},
		"no match": {rows: rows, keys: "zzz"},
		"empty":    {},
	}
	for name, st := range states {
		for _, w := range []int{100, 150} {
			t.Run(fmt.Sprintf("%s/%d", name, w), func(t *testing.T) {
				t.Parallel()
				main := image.Rect(0, 0, w, 32)
				d := newTestLeads(st.rows, main)
				for _, r := range st.keys {
					d.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
				}

				rect := leadsPanelRect(main)
				var out strings.Builder
				for _, line := range drawLeads(t, d, w, main.Dy()) {
					out.WriteString(ansi.Cut(line, rect.Min.X, rect.Max.X) + "\n")
				}

				golden.RequireEqual(t, []byte(out.String()))
			})
		}
	}
}
