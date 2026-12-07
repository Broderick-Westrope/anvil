package model

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

const (
	hyperlinkTestWidth  = 40
	hyperlinkTestHeight = 20
	longTestURL         = "https://example.com/a/very/long/path/that/keeps/going/forever?x=1"
)

// linkSegment is one row of a hyperlink as drawn on screen.
type linkSegment struct {
	row  int
	text string
	link uv.Link
}

// hyperlinkTestCases are the ways a long URL reaches the transcript.
func hyperlinkTestCases() map[string]chat.MessageItem {
	com := common.DefaultCommon(nil)
	assistant := func(text string, finished bool) chat.MessageItem {
		parts := []message.ContentPart{message.TextContent{Text: text}}
		if finished {
			parts = append(parts, message.Finish{Reason: message.FinishReasonEndTurn})
		}
		return chat.NewAssistantMessageItem(com.Styles, &message.Message{ID: "a1", Role: message.Assistant, Parts: parts})
	}
	return map[string]chat.MessageItem{
		"assistant bare url":         assistant("See "+longTestURL+" now.", true),
		"assistant link target":      assistant("See [the docs]("+longTestURL+") now.", true),
		"assistant bare url in list": assistant("1. first\n2. "+longTestURL, true),
		"assistant streaming":        assistant("See "+longTestURL+" now.", false),
		"user bare url": chat.NewUserMessageItem(com.Styles, &message.Message{
			ID:    "u1",
			Role:  message.User,
			Parts: []message.ContentPart{message.TextContent{Text: "See " + longTestURL + " now."}},
		}, nil),
	}
}

// drawChat draws item alone in a narrow chat.
func drawChat(t *testing.T, item chat.MessageItem) (*Chat, uv.ScreenBuffer) {
	t.Helper()
	c := NewChat(common.DefaultCommon(nil))
	c.SetSize(hyperlinkTestWidth, hyperlinkTestHeight)
	c.SetMessages(item)
	buf := uv.NewScreenBuffer(hyperlinkTestWidth, hyperlinkTestHeight)
	c.Draw(buf, buf.Bounds())
	return c, buf
}

// urlSegments returns each row's run of cells linked to longTestURL.
func urlSegments(buf uv.ScreenBuffer) []linkSegment {
	var segs []linkSegment
	for y := range buf.Height() {
		var seg *linkSegment
		for x := range buf.Width() {
			cell := buf.CellAt(x, y)
			if cell == nil || cell.Link.URL != longTestURL {
				continue
			}
			if seg == nil {
				segs = append(segs, linkSegment{row: y, link: cell.Link})
				seg = &segs[len(segs)-1]
			}
			seg.text += cell.Content
		}
	}
	return segs
}

// TestChatDraw_WrappedURLIsOneHyperlink verifies that a URL wrapped onto
// several rows is drawn as one OSC 8 hyperlink: every row carries the same
// URL and id, so terminals open and hover the whole URL from any row.
func TestChatDraw_WrappedURLIsOneHyperlink(t *testing.T) {
	t.Parallel()

	for name, item := range hyperlinkTestCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, buf := drawChat(t, item)
			segs := urlSegments(buf)
			require.GreaterOrEqual(t, len(segs), 2, "the URL must wrap for this test to be meaningful")

			var shown string
			for _, seg := range segs {
				require.Equal(t, segs[0].link, seg.link, "row %d must carry the same link", seg.row)
				shown += seg.text
			}
			require.Contains(t, segs[0].link.Params, "id=", "a wrapped link needs an id to be one link")
			require.Equal(t, segs[0].row+len(segs)-1, segs[len(segs)-1].row, "the URL's rows must be consecutive")
			if name != "assistant link target" {
				require.Equal(t, longTestURL, shown, "the link must cover the whole URL")
			}
		})
	}
}

// TestChatDraw_HyperlinksTakeNoCells verifies that hyperlinks don't shift
// the layout: each drawn row shows exactly the item's rendered text, the
// same as the rendered line with every escape sequence removed.
func TestChatDraw_HyperlinksTakeNoCells(t *testing.T) {
	t.Parallel()

	for name, item := range hyperlinkTestCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, buf := drawChat(t, item)
			rendered := c.list.Render()
			require.Contains(t, rendered, longTestURL+"\a", "the rendered output must hold the hyperlink")
			lines := strings.Split(rendered, "\n")
			for y, line := range lines {
				plain := ansi.Strip(line)
				require.LessOrEqual(t, ansi.StringWidth(line), hyperlinkTestWidth, "line %d overflows", y)
				require.Equal(t, ansi.StringWidth(plain), ansi.StringWidth(line), "line %d width", y)
				require.Equal(t, strings.TrimRight(plain, " "), strings.TrimRight(rowText(buf, y), " "), "row %d", y)
			}
		})
	}
}

// rowText returns the characters drawn on row y.
func rowText(buf uv.ScreenBuffer, y int) string {
	var sb strings.Builder
	for x := 0; x < buf.Width(); x++ {
		cell := buf.CellAt(x, y)
		switch {
		case cell == nil:
			sb.WriteByte(' ')
		case cell.Width > 0:
			sb.WriteString(cell.Content)
		}
	}
	return sb.String()
}

// TestChatRender_WrappedURLReopensOnEveryRow verifies the bytes sent to the
// terminal open the hyperlink on every row it covers. Moving to the next row
// closes the link, and an ultraviolet renderer that forgot it had closed it
// left only the first row clickable.
func TestChatRender_WrappedURLReopensOnEveryRow(t *testing.T) {
	t.Parallel()

	for name, item := range hyperlinkTestCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, buf := drawChat(t, item)
			segs := urlSegments(buf)
			require.GreaterOrEqual(t, len(segs), 2)

			var out bytes.Buffer
			r := uv.NewTerminalRenderer(&out, []string{"TERM=xterm-ghostty"})
			r.SetColorProfile(colorprofile.TrueColor)
			r.SetFullscreen(true)
			r.Render(buf.RenderBuffer)
			require.NoError(t, r.Flush())

			open := ansi.SetHyperlink(segs[0].link.URL, segs[0].link.Params)
			require.Equal(t, len(segs), strings.Count(out.String(), open), "the link must open once per row")
		})
	}
}

// TestChatHighlightContent_URLCopiesWithoutEscapes verifies that copying a
// selection over a hyperlinked URL yields plain text: dragging across the
// message copies its markdown source and double-clicking the URL copies the
// part of it on that row, neither with escape codes.
func TestChatHighlightContent_URLCopiesWithoutEscapes(t *testing.T) {
	t.Parallel()

	const source = "See " + longTestURL + " now."
	tests := map[string]struct {
		doubleClick bool
		want        string
	}{
		"drag across message": {want: source},
		"double-click url":    {doubleClick: true, want: "https://example.com/a/very/long/path/t"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			com := common.DefaultCommon(nil)
			item := chat.NewAssistantMessageItem(com.Styles, &message.Message{
				ID:   "a1",
				Role: message.Assistant,
				Parts: []message.ContentPart{
					message.TextContent{Text: source},
					message.Finish{Reason: message.FinishReasonEndTurn},
				},
			})
			c, buf := drawChat(t, item)
			segs := urlSegments(buf)
			require.GreaterOrEqual(t, len(segs), 2)

			lines := strings.Split(ansi.Strip(item.RawRender(c.list.Width())), "\n")
			first, last := -1, -1
			for i, line := range lines {
				if strings.Contains(line, "See") && first < 0 {
					first = i
				}
				if strings.Contains(line, "now.") {
					last = i
				}
			}
			require.GreaterOrEqual(t, first, 0)
			require.Greater(t, last, first)

			if tc.doubleClick {
				urlLine := segs[0].row
				x := chat.MessageLeftPaddingTotal + 2
				c.HandleMouseDown(x, urlLine)
				c.HandleMouseDown(x, urlLine)
				c.HandleMouseUp(x, urlLine)
			} else {
				startCol := strings.Index(lines[first], "See")
				endCol := strings.Index(lines[last], "now.") + len("now.")
				c.mouseDownItem, c.mouseDragItem = 0, 0
				c.mouseDownY, c.mouseDownX = first, startCol+chat.MessageLeftPaddingTotal
				c.mouseDragY, c.mouseDragX = last, endCol+chat.MessageLeftPaddingTotal
				item.(interface {
					SetHighlight(startLine, startCol, endLine, endCol int)
				}).SetHighlight(first, startCol+chat.MessageLeftPaddingTotal, last, endCol+chat.MessageLeftPaddingTotal)
			}
			c.list.Render()

			got := c.HighlightContent()
			require.NotContains(t, got, "\x1b", "copied text must have no escape codes")
			require.Equal(t, tc.want, got)
		})
	}
}

// TestChatDraw_BareURLLeavesTrailingPunctuationOut verifies that the
// punctuation after a bare URL isn't linked: a closing paren with no
// opening one in the URL, and a sentence's full stop after it.
func TestChatDraw_BareURLLeavesTrailingPunctuationOut(t *testing.T) {
	t.Parallel()

	const pr = "https://github.com/eucalyptusvc/agent.engineer/pull/306"
	const wiki = "https://en.wikipedia.org/wiki/Go_(language)"
	tests := map[string]struct {
		text string
		want string
	}{
		"in parens before a full stop": {text: "See (" + pr + ").", want: pr},
		"in parens":                    {text: "See (" + pr + ") now.", want: pr},
		"before a comma":               {text: "See " + pr + ", then merge.", want: pr},
		"with its own parens":          {text: "See " + wiki + ".", want: wiki},
		"with its own parens, wrapped": {text: "See (" + wiki + ").", want: wiki},
	}
	com := common.DefaultCommon(nil)
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			item := chat.NewAssistantMessageItem(com.Styles, &message.Message{
				ID:    "a1",
				Role:  message.Assistant,
				Parts: []message.ContentPart{message.TextContent{Text: tc.text}, message.Finish{Reason: message.FinishReasonEndTurn}},
			})
			_, buf := drawChat(t, item)
			links := map[string]bool{}
			for y := range buf.Height() {
				for x := range buf.Width() {
					if cell := buf.CellAt(x, y); cell != nil && cell.Link.URL != "" {
						links[cell.Link.URL] = true
					}
				}
			}
			require.Equal(t, map[string]bool{tc.want: true}, links)
		})
	}
}
