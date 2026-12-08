package dialog

import (
	"fmt"
	"image"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/Broderick-Westrope/anvil/internal/ui/common"
)

// LeadsID is the identifier of the chief window's Leads panel.
const LeadsID = "leads"

const (
	leadsPanelMaxWidth = 44
	// leadsPanelMinWidth is the narrowest side panel; below it the panel
	// takes the whole main area.
	leadsPanelMinWidth = 30
	leadsQuestionLines = 2
)

// LeadRow is one lead as the panel shows it.
type LeadRow struct {
	SessionID string
	// Group is the lead's display state; consecutive rows with the same
	// group are listed under one header.
	Group string
	// Glyph is the styled state glyph; Plain the same glyph unstyled, for
	// the focused row.
	Glyph, Plain  string
	Title, Handle string
	// Status follows the handle on the muted line ("working for 4m ·
	// $1.20").
	Status string
	// Question is the question left for the user, or ""; Note follows it
	// ("+1 more", "chief proposes: …").
	Question, Note string
	// WithChief is an open question the chief still has, or "".
	WithChief string
	// Tool is what a working lead is on ("on bash"), or "".
	Tool string
	// Viewed marks the lead on screen.
	Viewed bool
}

// ActionOpenLead asks to drill into a lead.
type ActionOpenLead struct {
	SessionID, Title string
}

var (
	leadsToggleKey = key.NewBinding(key.WithKeys("ctrl+x"))
	leadsUpKey     = key.NewBinding(key.WithKeys("up", "ctrl+p"))
	leadsDownKey   = key.NewBinding(key.WithKeys("down", "ctrl+n"))
	leadsOpenKey   = key.NewBinding(key.WithKeys("enter"))
)

// Leads is the Leads panel: a pop-out anchored to the right edge of the
// main chat area that lists the chief's leads, grouped by state. It is
// drawn with the full screen, so it asks area for the main area each time.
type Leads struct {
	com  *common.Common
	area func() image.Rectangle
	rows []LeadRow
	// selected is the SessionID of the focused row.
	selected string
	filter   string
	// offset is the first body line shown.
	offset int
	// clickIDs is the lead on each drawn body line, from screen row
	// clickTop down, for clicks within columns clickX.
	clickTop int
	clickIDs []string
	clickX   [2]int
}

var _ Dialog = (*Leads)(nil)

// NewLeads creates the panel over rows, in display order. area returns the
// main chat area to draw in.
func NewLeads(com *common.Common, rows []LeadRow, area func() image.Rectangle) *Leads {
	d := &Leads{com: com, area: area}
	d.SetRows(rows)
	return d
}

// SetRows replaces the rows, keeping the selected lead while it's there.
func (d *Leads) SetRows(rows []LeadRow) {
	d.rows = rows
	d.ensureSelection()
}

// Selected is the SessionID of the focused lead, or "".
func (d *Leads) Selected() string { return d.selected }

func (d *Leads) visible() []LeadRow {
	if d.filter == "" {
		return d.rows
	}
	needle := strings.ToLower(d.filter)
	var out []LeadRow
	for _, row := range d.rows {
		if strings.Contains(strings.ToLower(row.Title+"\n"+row.Handle+"\n"+row.Question+"\n"+row.WithChief), needle) {
			out = append(out, row)
		}
	}
	return out
}

func (d *Leads) selectedIndex(rows []LeadRow) int {
	return slices.IndexFunc(rows, func(r LeadRow) bool { return r.SessionID == d.selected })
}

func (d *Leads) ensureSelection() {
	rows := d.visible()
	if d.selectedIndex(rows) >= 0 {
		return
	}
	d.selected = ""
	if len(rows) > 0 {
		d.selected = rows[0].SessionID
	}
}

func (d *Leads) move(delta int) {
	rows := d.visible()
	if len(rows) == 0 {
		return
	}
	i := (d.selectedIndex(rows) + delta + len(rows)) % len(rows)
	d.selected = rows[i].SessionID
}

// ID implements Dialog.
func (d *Leads) ID() string { return LeadsID }

func (d *Leads) open(id string) Action {
	for _, row := range d.visible() {
		if row.SessionID == id {
			return ActionOpenLead{SessionID: id, Title: row.Title}
		}
	}
	return nil
}

// HandleMsg implements Dialog.
func (d *Leads) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft || msg.X < d.clickX[0] || msg.X >= d.clickX[1] {
			return nil
		}
		if i := msg.Y - d.clickTop; i >= 0 && i < len(d.clickIDs) && d.clickIDs[i] != "" {
			d.selected = d.clickIDs[i]
			return d.open(d.selected)
		}
	case tea.KeyPressMsg:
		return d.handleKey(msg)
	}
	return nil
}

func (d *Leads) handleKey(msg tea.KeyPressMsg) Action {
	switch {
	case key.Matches(msg, leadsToggleKey):
		return ActionClose{}
	case key.Matches(msg, CloseKey):
		if d.filter != "" {
			d.setFilter("")
			return nil
		}
		return ActionClose{}
	case key.Matches(msg, leadsUpKey), d.filter == "" && msg.String() == "k":
		d.move(-1)
	case key.Matches(msg, leadsDownKey), d.filter == "" && msg.String() == "j":
		d.move(1)
	case key.Matches(msg, leadsOpenKey):
		return d.open(d.selected)
	case msg.String() == "backspace":
		if r := []rune(d.filter); len(r) > 0 {
			d.setFilter(string(r[:len(r)-1]))
		}
	case msg.String() == "ctrl+u":
		d.setFilter("")
	case msg.Text != "" && msg.Mod&^tea.ModShift == 0:
		d.setFilter(d.filter + msg.Text)
	}
	return nil
}

func (d *Leads) setFilter(filter string) {
	d.filter = filter
	d.offset = 0
	d.ensureSelection()
}

// leadsPanelRect is where the panel sits in main: against its right edge,
// its full height.
func leadsPanelRect(main image.Rectangle) image.Rectangle {
	width := min(leadsPanelMaxWidth, main.Dx()/3)
	if width < leadsPanelMinWidth {
		width = main.Dx()
	}
	return image.Rect(main.Max.X-width, main.Min.Y, main.Max.X, main.Max.Y)
}

// leadsLine is one body line and the lead it belongs to.
type leadsLine struct {
	text string
	id   string
}

// Draw implements Dialog.
func (d *Leads) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	main := area
	if d.area != nil {
		if a := d.area(); !a.Empty() {
			main = a
		}
	}
	rect := leadsPanelRect(main)
	frame := d.com.Styles.Dialog.View
	innerW := rect.Dx() - frame.GetHorizontalFrameSize()
	innerH := rect.Dy() - frame.GetVerticalFrameSize()
	if innerW < 4 || innerH < 3 {
		return nil
	}
	lineW := max(0, innerW-d.com.Styles.Dialog.NormalItem.GetHorizontalFrameSize())

	head := []string{d.fit(d.com.Styles.Resource.Heading.Render("Leads"), lineW, false)}
	if d.filter != "" {
		head = append(head, d.fit(d.muted().Render("/ "+d.filter), lineW, false))
	}
	head = append(head, d.fit("", lineW, false))
	foot := []string{d.fit(d.muted().Render("↑↓ move · enter open · esc close"), lineW, false)}

	body, selTop, selBot := d.body(lineW)
	bodyH := max(1, innerH-len(head)-len(foot))
	if selTop >= 0 {
		if selBot-d.offset > bodyH {
			d.offset = selBot - bodyH
		}
		if selTop < d.offset {
			d.offset = selTop
		}
	}
	d.offset = max(0, min(d.offset, len(body)-bodyH))
	shown := body[d.offset:min(len(body), d.offset+bodyH)]
	d.clickIDs = d.clickIDs[:0]
	lines := slices.Clone(head)
	for _, l := range shown {
		lines = append(lines, l.text)
		d.clickIDs = append(d.clickIDs, l.id)
	}
	for range bodyH - len(shown) {
		lines = append(lines, d.fit("", lineW, false))
	}
	lines = append(lines, foot...)
	lines = lines[:min(len(lines), innerH)]
	uv.NewStyledString(frame.Render(strings.Join(lines, "\n"))).Draw(scr, rect)

	d.clickTop = rect.Min.Y + frame.GetBorderTopSize() + frame.GetPaddingTop() + len(head)
	d.clickX = [2]int{rect.Min.X, rect.Max.X}
	return nil
}

// body renders the grouped rows, returning the lines and the first and
// past-the-last line of the focused lead, or -1 when none is.
func (d *Leads) body(lineW int) (body []leadsLine, selTop, selBot int) {
	add := func(text, id string) { body = append(body, leadsLine{text: text, id: id}) }
	muted := d.muted()
	rows := d.visible()
	if len(rows) == 0 {
		msg := "No leads yet"
		if d.filter != "" {
			msg = "No leads match"
		}
		add(d.fit(muted.Render(msg), lineW, false), "")
	}
	selTop = -1
	for i := 0; i < len(rows); {
		group := rows[i].Group
		n := 1
		for i+n < len(rows) && rows[i+n].Group == group {
			n++
		}
		if len(body) > 0 {
			add(d.fit("", lineW, false), "")
		}
		add(d.fit(muted.Render(fmt.Sprintf("%s %d", strings.ToUpper(group), n)), lineW, false), "")
		for j, row := range rows[i : i+n] {
			focused := row.SessionID == d.selected
			if focused {
				selTop = len(body)
				if j == 0 {
					// Keep the group header in view with its first row.
					selTop--
				}
			}
			for _, line := range d.rowLines(row, lineW, focused) {
				add(line, row.SessionID)
			}
			if focused {
				selBot = len(body)
			}
		}
		i += n
	}
	return body, selTop, selBot
}

// rowLines renders one lead: its glyph and title, its muted status line,
// and its question, chief question or tool.
func (d *Leads) rowLines(row LeadRow, lineW int, focused bool) []string {
	muted := d.muted()
	marker := "  "
	if row.Viewed {
		marker = "› "
	}
	glyph := row.Glyph
	if focused {
		glyph = row.Plain
	}
	lines := []string{
		d.fit(marker+glyph+" "+lipgloss.NewStyle().Bold(true).Render(row.Title), lineW, focused),
		d.fit("    "+muted.Render(joinNonEmpty(" · ", row.Handle, row.Status)), lineW, focused),
	}
	if row.Question != "" {
		for _, q := range wrapLeadQuestion(row.Question, max(1, lineW-4)) {
			lines = append(lines, d.fit("    "+q, lineW, focused))
		}
		if row.Note != "" {
			lines = append(lines, d.fit("    "+muted.Render(row.Note), lineW, focused))
		}
	}
	if row.WithChief != "" {
		lines = append(lines, d.fit("    "+muted.Render("with chief: "+row.WithChief), lineW, focused))
	}
	if row.Tool != "" {
		lines = append(lines, d.fit("    "+muted.Render(row.Tool), lineW, focused))
	}
	return lines
}

func (d *Leads) muted() lipgloss.Style { return d.com.Styles.Dialog.ListItem.InfoBlurred }

// fit renders one panel line padded to lineW. A focused line is drawn
// plain inside the selection style: a nested style ends with a reset that
// would cut the highlight short.
func (d *Leads) fit(line string, lineW int, focused bool) string {
	line = ansi.Truncate(line, lineW, "…")
	if focused {
		line = ansi.Strip(line)
	}
	pad := strings.Repeat(" ", max(0, lineW-lipgloss.Width(line)))
	if focused {
		return d.com.Styles.Dialog.SelectedItem.Render(line + pad)
	}
	return d.com.Styles.Dialog.NormalItem.Render(line + pad)
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

// wrapLeadQuestion wraps q to width, keeping at most leadsQuestionLines
// lines and marking a cut with "…".
func wrapLeadQuestion(q string, width int) []string {
	q = strings.Join(strings.Fields(q), " ")
	lines := strings.Split(ansi.Wrap(q, width, ""), "\n")
	if len(lines) <= leadsQuestionLines {
		return lines
	}
	lines = lines[:leadsQuestionLines]
	last := leadsQuestionLines - 1
	lines[last] = ansi.Truncate(lines[last], width-1, "") + "…"
	return lines
}
