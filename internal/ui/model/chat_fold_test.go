package model

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/attachments"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/list"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// foldFixture builds chat items for fold tests, one second apart.
type foldFixture struct {
	com *common.Common
	cfg *config.Config
	now int64
}

func newFoldFixture() *foldFixture {
	return &foldFixture{
		com: common.DefaultCommon(nil),
		cfg: &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()},
		now: 2_000_000,
	}
}

func (f *foldFixture) tick() int64 {
	f.now++
	return f.now
}

func (f *foldFixture) user(id, text string) chat.MessageItem {
	msg := &message.Message{ID: id, Role: message.User, CreatedAt: f.tick(), Parts: []message.ContentPart{message.TextContent{Text: text}}}
	return chat.NewUserMessageItem(f.com.Styles, msg, attachments.NewRenderer(f.com.Styles.Attachments))
}

func (f *foldFixture) notice(id string) chat.MessageItem {
	msg := &message.Message{ID: id, Role: message.User, MessageType: message.MessageTypeJobEvent, CreatedAt: f.tick(), Parts: []message.ContentPart{message.TextContent{Text: "- Job 019 printed a line matching your watch (ready): up"}}}
	return chat.NewJobEventMessageItem(f.com.Styles, msg)
}

func (f *foldFixture) msg(id, text string, reason message.FinishReason) *message.Message {
	msg := &message.Message{ID: id, Role: message.Assistant, CreatedAt: f.tick(), Parts: []message.ContentPart{message.TextContent{Text: text}}}
	if reason != "" {
		msg.Parts = append(msg.Parts, message.Finish{Reason: reason, Time: f.tick()})
	}
	return msg
}

func (f *foldFixture) assistant(id, text string, reason message.FinishReason) chat.MessageItem {
	return chat.NewAssistantMessageItem(f.com.Styles, f.msg(id, text, reason))
}

// tool is a finished bash call printing out, failed when failed.
func (f *foldFixture) tool(id, out string, failed bool) chat.MessageItem {
	call := message.ToolCall{ID: id, Name: "bash", Input: `{"command":"echo ` + id + `"}`, Finished: true}
	result := &message.ToolResult{ToolCallID: id, Content: out, IsError: failed, FinishedAt: f.tick() * 1000}
	return chat.NewToolMessageItem(f.com.Styles, "msg-"+id, call, result, false, chat.ToolItemOptions{})
}

func (f *foldFixture) info(msg *message.Message) chat.MessageItem {
	return chat.NewAssistantInfoItem(f.com.Styles, msg, f.cfg, time.Unix(msg.CreatedAt-3, 0))
}

// finishedTurn is a user message, two tool calls, a reply and its footer.
func (f *foldFixture) finishedTurn(prefix string) []chat.MessageItem {
	reply := f.msg(prefix+"a", "The answer for "+prefix+".", message.FinishReasonEndTurn)
	return []chat.MessageItem{
		f.user(prefix+"u", "Question "+prefix),
		f.tool(prefix+"t1", "out-"+prefix+"1", false),
		f.tool(prefix+"t2", "out-"+prefix+"2", false),
		chat.NewAssistantMessageItem(f.com.Styles, reply),
		f.info(reply),
	}
}

// listIDs is the IDs of the items the list shows.
func listIDs(c *Chat) []string {
	var ids []string
	for i := range c.list.Len() {
		ids = append(ids, c.list.ItemAt(i).(chat.MessageItem).ID())
	}
	return ids
}

// summaryAt is the summary line at list index i.
func summaryAt(t *testing.T, c *Chat, i int) *chat.TurnSummaryItem {
	t.Helper()
	s, ok := c.list.ItemAt(i).(*chat.TurnSummaryItem)
	require.True(t, ok, "item %d is a summary line", i)
	return s
}

func newFoldChat(f *foldFixture, width, height int, items ...chat.MessageItem) *Chat {
	c := NewChat(f.com)
	c.SetSize(width, height)
	c.SetMessages(items...)
	return c
}

func TestChatFoldsAFinishedTurn(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)

	require.Equal(t, []string{"xu", "xa", "xu:turn-summary"}, listIDs(c), "the message, the reply and one line")
	line := ansi.Strip(summaryAt(t, c, 2).Render(100))
	require.Contains(t, line, "2 tools")
	require.Contains(t, line, "via", "the footer shares the line")
	require.Equal(t, 5, c.Len(), "folded items are kept")
	require.NotNil(t, c.MessageItem("xt1"), "folded items are found by ID")
	require.NotNil(t, c.MessageItem(chat.AssistantInfoID("xa")))

	tool := c.MessageItem("xt2").(chat.ToolMessageItem)
	tool.SetResult(&message.ToolResult{ToolCallID: "xt2", Content: "redone", IsError: true})
	require.Contains(t, ansi.Strip(summaryAt(t, c, 2).Render(100)), "1 failed", "a folded item's result still counts")
}

func TestChatTogglesATurn(t *testing.T) {
	t.Parallel()

	expanded := []string{"xu", "xt1", "xt2", "xa", "xu:turn-summary"}
	folded := []string{"xu", "xa", "xu:turn-summary"}
	tests := map[string]func(u *UI){
		"space": func(u *UI) { u.handleKeyPressMsg(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}) },
		"enter": func(u *UI) { u.handleKeyPressMsg(tea.KeyPressMsg{Code: tea.KeyEnter}) },
		"click": func(u *UI) {
			u.chat.pendingClickID++
			handled, _ := u.chat.HandleDelayedClick(DelayedClickMsg{ClickID: u.chat.pendingClickID})
			require.True(t, handled)
		},
	}
	for name, toggle := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFoldFixture()
			u := newTestUI()
			u.chat = newFoldChat(f, 100, 40, f.finishedTurn("x")...)
			u.focus = uiFocusMain
			u.dialog = dialog.NewOverlay()
			u.keyMap = DefaultKeyMap()
			u.chat.Focus()
			u.chat.SelectLast()
			require.IsType(t, &chat.TurnSummaryItem{}, u.chat.SelectedItem())

			toggle(u)
			require.Equal(t, expanded, listIDs(u.chat), "the actions show in place, above the reply")
			require.Contains(t, ansi.Strip(summaryAt(t, u.chat, 4).Render(100)), chat.TurnExpandedIcon)

			toggle(u)
			require.Equal(t, folded, listIDs(u.chat))
		})
	}
}

// tallTurns is two finished turns with tall tool output, so the chat
// scrolls.
func tallTurns(f *foldFixture) []chat.MessageItem {
	items := f.finishedTurn("a")
	items[1] = f.tool("at1", strings.Repeat("line\n", 8), false)
	items = append(items, f.finishedTurn("b")...)
	return append(items, f.finishedTurn("c")...)
}

func TestChatToggleKeepsTheSummaryOnItsRow(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 12, tallTurns(f)...)
	c.SetFollow(false)
	c.ScrollToTop()
	c.Focus()
	c.SetSelected(4)
	s, ok := c.SelectedItem().(*chat.TurnSummaryItem)
	require.True(t, ok, "the footer selects its summary line")
	require.Equal(t, "au", s.Key())
	row := c.list.ItemRow(c.indexInList(s))

	c.ToggleExpandedSelectedItem()
	require.True(t, s.Expanded())
	require.Equal(t, row, c.list.ItemRow(c.indexInList(s)), "expanding keeps the line's row")
	idx, line := c.list.ScrollPosition()
	require.Positive(t, idx+line, "the view moved down to keep the line still")

	c.ToggleExpandedSelectedItem()
	require.False(t, s.Expanded())
	require.Equal(t, row, c.list.ItemRow(c.indexInList(s)), "collapsing keeps it too")
	require.Same(t, s, c.SelectedItem())
}

func TestChatExpandUnderATallReplyShowsTheFold(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	reply := f.msg("xa", strings.Repeat("Long answer paragraph.\n\n", 20), message.FinishReasonEndTurn)
	c := newFoldChat(f, 100, 8,
		f.user("xu", "Q"), f.tool("xt1", "one", false), f.tool("xt2", "two", false),
		chat.NewAssistantMessageItem(f.com.Styles, reply), f.info(reply),
	)
	c.SetFollow(false)
	c.Focus()
	c.SelectLast()
	s := c.SelectedItem().(*chat.TurnSummaryItem)
	require.Positive(t, c.list.ItemRow(c.indexInList(s)), "precondition: the line is on screen")

	c.ToggleExpandedSelectedItem()

	idx, line := c.list.ScrollPosition()
	require.Equal(t, "xt1", c.list.ItemAt(idx).(chat.MessageItem).ID(), "the first folded item is at the top")
	require.Zero(t, line)
}

func TestChatFollowingKeepsFollowingOnToggle(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 12, tallTurns(f)...)
	c.Focus()
	c.SelectLast()
	require.True(t, c.Follow())

	c.ToggleExpandedSelectedItem()

	require.True(t, c.Follow())
	require.True(t, c.AtBottom())
}

func TestChatStreamingFoldsWhenTextStarts(t *testing.T) {
	t.Parallel()

	m := newSplitTestUI()
	m.chat.SetSize(100, 40)
	m.appendSessionMessage(message.Message{ID: "u", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "Go"}}})
	step1 := message.Message{ID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "t1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse},
	}}
	m.appendSessionMessage(step1)
	m.updateSessionMessage(step1)
	require.Equal(t, []string{"u", "t1"}, listIDs(m.chat), "rows stream until text starts")

	step2 := message.Message{ID: "s2", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: ""}}}
	m.appendSessionMessage(step2)
	step2.Parts = []message.ContentPart{
		message.TextContent{Text: "Found it, checking"},
		message.ToolCall{ID: "t2", Name: "bash", Input: `{"command":"cat"}`},
	}
	m.updateSessionMessage(step2)

	require.Equal(t, []string{"u", "s2", "u:turn-summary", "t2"}, listIDs(m.chat), "earlier rows fold; the step's own call shows below")
}

func TestChatKeepsTrailingRowsVisible(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40,
		f.user("u", "Q"), f.tool("t1", "ok", false),
		f.assistant("a", "Trying the fix", message.FinishReasonToolUse), f.tool("t2", "boom", true),
	)

	require.Equal(t, []string{"u", "a", "u:turn-summary", "t2"}, listIDs(c), "the failure after the text stays visible")
}

func TestChatNoticeMidRunFoldsIntoOneSummary(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40,
		f.user("u", "Q"), f.notice("n0"), f.tool("t1", "ok", false), f.notice("n1"),
		f.tool("t2", "ok", false), f.assistant("a", "Done", message.FinishReasonEndTurn),
	)

	require.Equal(t, []string{"u", "a", "u:turn-summary"}, listIDs(c))
}

func TestChatFoldsASilentWakeIntoOneLine(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	quiet := f.msg("qa", "", message.FinishReasonEndTurn)
	items := append(f.finishedTurn("x"),
		f.notice("n1"), f.tool("qt1", "ok", false), chat.NewAssistantMessageItem(f.com.Styles, quiet), f.info(quiet),
	)
	c := newFoldChat(f, 100, 40, items...)

	require.Equal(t, []string{"xu", "xa", "xu:turn-summary", "n1:turn-summary"}, listIDs(c), "the wake shows as one line")
	line := ansi.Strip(summaryAt(t, c, 3).Render(100))
	require.Contains(t, line, "handled 1 background update · 1 tool")
	require.NotContains(t, line, "via", "a silent wake shows no footer")

	c.toggleTurn(summaryAt(t, c, 3))
	require.Equal(t, []string{"xu", "xa", "xu:turn-summary", "n1:turn-summary", "n1", "qt1", "qa", chat.AssistantInfoID("qa")}, listIDs(c), "opening it shows the notice and its rows below the line")

	c.toggleTurn(summaryAt(t, c, 3))
	require.Equal(t, []string{"xu", "xa", "xu:turn-summary", "n1:turn-summary"}, listIDs(c))
}

func TestChatOpeningASilentWakeAtTheTopShowsItsRows(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	items := tallTurns(f)
	quiet := f.msg("qa", "", message.FinishReasonEndTurn)
	items = append(items, f.notice("n1"), f.tool("qt1", "ok", false), chat.NewAssistantMessageItem(f.com.Styles, quiet), f.info(quiet))
	items = append(items, f.finishedTurn("d")...)
	c := newFoldChat(f, 100, 6, items...)
	line := c.indexInList(c.fold.summaries["n1"])
	c.follow = false
	c.list.SetScrollPosition(line, 0)

	c.toggleTurn(c.fold.summaries["n1"])

	top, _ := c.list.VisibleItemIndices()
	require.Equal(t, "n1:turn-summary", c.list.ItemAt(top).(chat.MessageItem).ID(), "the line keeps the top row")
	require.Equal(t, "n1", c.list.ItemAt(top+1).(chat.MessageItem).ID(), "its notice opens right below it")
}

func TestChatSelectingAFoldedNoticeOpensItsWake(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	quiet := f.msg("qa", "", message.FinishReasonEndTurn)
	c := newFoldChat(f, 100, 40, f.notice("n1"), f.tool("qt1", "ok", false), chat.NewAssistantMessageItem(f.com.Styles, quiet), f.info(quiet))
	require.Equal(t, []string{"n1:turn-summary"}, listIDs(c))

	c.SetSelected(0)

	require.Equal(t, "n1", c.SelectedItem().(chat.MessageItem).ID(), "the notice shows once selected")
}

func TestChatScrolledUpReaderKeepsRowsUntilFollowing(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 10, f.user("u", "Q"), f.tool("t1", "ok", false), f.tool("t2", "ok", false))
	c.SetFollow(false)
	c.ScrollToTop()
	require.Contains(t, listIDs(c), "t1")

	c.AppendMessages(f.assistant("a", "Now the answer", ""))

	require.Equal(t, []string{"u", "t1", "t2", "a", "u:turn-summary"}, listIDs(c), "rows on screen stay while reading")
	require.True(t, summaryAt(t, c, 4).Expanded())

	c.ScrollToBottom()

	require.Equal(t, []string{"u", "a", "u:turn-summary"}, listIDs(c), "following again folds the turn")
}

func TestChatFoldAboveTheViewKeepsTopAndSelection(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	items := []chat.MessageItem{f.user("u", "Q")}
	for _, id := range []string{"t1", "t2", "t3", "t4"} {
		items = append(items, f.tool(id, strings.Repeat("x\n", 4), false))
	}
	items = append(items,
		f.assistant("a1", "Midway", message.FinishReasonToolUse), f.tool("t5", "ok", false),
		f.assistant("a2", "", ""),
	)
	c := newFoldChat(f, 100, 6, items...)
	c.SetFollow(false)
	c.Focus()
	c.SetSelected(0)
	require.Contains(t, listIDs(c), "t5", "precondition: a1 is the reply")

	// The new text streams in taller than the view, with the reader in
	// it, before the fold catches up.
	a2 := c.MessageItem("a2").(*chat.AssistantMessageItem)
	a2.SetMessage(f.msg("a2", strings.Repeat("Final words.\n\n", 10), ""))
	c.list.SetScrollPosition(c.indexInList(a2), 2)
	top, line := c.list.ScrollPosition()
	topItem := c.list.ItemAt(top)
	selected := c.SelectedItem()
	require.False(t, c.list.SelectedItemInView(), "precondition: the selection is above the view")

	c.Refold()

	require.NotContains(t, listIDs(c), "a1", "the fold grew to the new text")
	require.NotContains(t, listIDs(c), "t5")
	newTop, newLine := c.list.ScrollPosition()
	require.Same(t, topItem, c.list.ItemAt(newTop), "the top row is unchanged")
	require.Equal(t, line, newLine)
	require.Same(t, selected, c.SelectedItem(), "so is the selection")
}

func TestChatKeepsAFooterForAnotherMessage(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	halted := f.msg("h", "", message.FinishReasonEndTurn)
	c := newFoldChat(f, 100, 40,
		f.user("u", "Q"), f.tool("t1", "ok", false),
		f.assistant("a", "Next", message.FinishReasonToolUse), f.tool("t2", "denied", true), f.info(halted),
	)

	require.Equal(t, []string{"u", "a", "u:turn-summary", "t2", chat.AssistantInfoID("h")}, listIDs(c))
	line := ansi.Strip(summaryAt(t, c, 2).Render(100))
	require.NotContains(t, line, "via", "the footer stays on its own line")
}

func TestChatToggleAllFoldsOpensThenClosesEveryTurn(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, append(f.finishedTurn("x"), f.finishedTurn("y")...)...)

	open, ok := c.ToggleAllFolds()
	require.True(t, open)
	require.True(t, ok)
	require.Equal(t, []string{
		"xu", "xt1", "xt2", "xa", "xu:turn-summary",
		"yu", "yt1", "yt2", "ya", "yu:turn-summary",
	}, listIDs(c), "every turn opens and keeps its line")

	open, _ = c.ToggleAllFolds()
	require.False(t, open)
	require.Equal(t, []string{"xu", "xa", "xu:turn-summary", "yu", "ya", "yu:turn-summary"}, listIDs(c))
}

func TestChatToggleAllFoldsWithNothingFolded(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.user("u", "Q"), f.assistant("a", "Hi", message.FinishReasonEndTurn))

	_, ok := c.ToggleAllFolds()

	require.False(t, ok)
	require.Empty(t, c.fold.userOpen)
}

func TestChatEnterTogglesOneTurnAfterToggleAllFolds(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, append(f.finishedTurn("x"), f.finishedTurn("y")...)...)
	c.ToggleAllFolds()

	c.toggleTurn(c.fold.summaries["xu"])
	require.Equal(t, []string{"xu", "xa", "xu:turn-summary", "yu", "yt1", "yt2", "ya", "yu:turn-summary"}, listIDs(c),
		"only the turn under the cursor closes")

	open, _ := c.ToggleAllFolds()
	require.True(t, open, "a closed turn on screen means the next toggle opens them all")
	require.Contains(t, listIDs(c), "xt1")
}

func TestChatToggleAllFoldsReplacesSingleTurnChoices(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, append(f.finishedTurn("x"), f.finishedTurn("y")...)...)
	c.toggleTurn(c.fold.summaries["yu"])

	open, _ := c.ToggleAllFolds()
	require.True(t, open, "x was still closed")
	open, _ = c.ToggleAllFolds()
	require.False(t, open)

	require.Equal(t, []string{"xu", "xa", "xu:turn-summary", "yu", "ya", "yu:turn-summary"}, listIDs(c),
		"y closes with the rest rather than remembering it was opened")
}

func TestChatToggleAllFoldsGoesByTurnsOnScreen(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	var items []chat.MessageItem
	for _, p := range []string{"a", "b", "c", "d", "e", "f"} {
		items = append(items, f.finishedTurn(p)...)
	}
	c := newFoldChat(f, 100, 10, items...)
	c.ToggleAllFolds()
	c.ScrollToTop()
	c.toggleTurn(c.fold.summaries["au"])
	c.ScrollToBottom()
	start, _ := c.list.VisibleItemIndices()
	require.Greater(t, start, c.indexInList(c.fold.summaries["au"]), "precondition: the closed turn is off screen")

	open, _ := c.ToggleAllFolds()

	require.False(t, open, "every turn on screen is open, so A closes them")
	require.NotContains(t, listIDs(c), "ft1")
}

func TestChatToggleAllFoldsCountsATurnByItsRowsOnScreen(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	items := append(f.finishedTurn("x"), f.finishedTurn("y")...)
	c := newFoldChat(f, 100, 4, items...)
	c.SetFollow(false)
	c.toggleTurn(c.fold.summaries["xu"])
	c.ScrollToTop()
	start, end := c.list.VisibleItemIndices()
	line := c.indexInList(c.fold.summaries["xu"])
	require.False(t, start <= line && line <= end, "precondition: x's line is off screen, its rows aren't")

	open, _ := c.ToggleAllFolds()

	require.False(t, open, "x is open on screen and y off screen doesn't count")
}

func TestChatToggleAllFoldsCoversTheRunningTurn(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, append(f.finishedTurn("x"), f.user("u", "Q"), f.tool("t1", "ok", false))...)

	open, _ := c.ToggleAllFolds()
	require.True(t, open)

	c.AppendMessages(f.assistant("a", "Answer", message.FinishReasonEndTurn))
	c.Refold()
	require.Equal(t, []string{"u", "t1", "a", "u:turn-summary"}, listIDs(c)[5:], "it opens as A said once it folds")
}

func TestChatToggleAllFoldsLeavesALoneRunningTurnToConfig(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.user("u", "Q"), f.tool("t1", "ok", false))

	_, ok := c.ToggleAllFolds()
	require.False(t, ok, "nothing has folded yet, so A says so and stores nothing")
	require.Empty(t, c.fold.userOpen)
}

func TestChatARunningTurnClosedWithAStaysClosedForAScrolledUpReader(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, append(f.finishedTurn("x"), f.user("u", "Q"), f.tool("t1", "ok", false))...)
	c.SetFollow(false)
	c.ToggleAllFolds()
	open, _ := c.ToggleAllFolds()
	require.False(t, open)

	c.AppendMessages(f.assistant("a", "Answer", message.FinishReasonEndTurn))

	require.NotContains(t, listIDs(c), "t1", "the reader closed it, so it doesn't open for them")
}

func TestChatATurnThatFoldsDuringAnotherTurnsToggleStaysFolded(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	reply := f.assistant("a", "", message.FinishReasonToolUse)
	c := newFoldChat(f, 100, 40, append(f.finishedTurn("x"), f.user("u", "Q"), f.tool("t1", "ok", false), reply)...)
	c.SetFollow(false)
	require.Contains(t, listIDs(c), "t1", "precondition: no reply yet, nothing folds")

	reply.(*chat.AssistantMessageItem).SetMessage(f.msg("a", "Answer", message.FinishReasonEndTurn))
	c.toggleTurn(c.fold.summaries["xu"])

	require.NotContains(t, listIDs(c), "t1", "only a refold opens a newly folding turn for the reader")
}

func TestChatToggleAllFoldsCountsATurnWhoseLineAloneIsOnScreen(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 6, append(f.finishedTurn("x"), f.finishedTurn("y")...)...)
	c.SetFollow(false)
	c.toggleTurn(c.fold.summaries["yu"])
	c.list.SetScrollPosition(c.indexInList(c.fold.summaries["xu"]), 0)
	onScreen := c.itemsOnScreen()
	require.Contains(t, onScreen, list.Item(c.fold.summaries["xu"]), "precondition: x's line is on screen")
	require.NotContains(t, onScreen, list.Item(c.items[0]), "precondition: x's other rows aren't")
	require.NotContains(t, onScreen, list.Item(c.items[3]))

	open, _ := c.ToggleAllFolds()

	require.True(t, open, "x is closed on screen, so A opens every turn")
}

func TestChatToggleAllFoldsAlternatesWhenOnlyARunningTurnIsOnScreen(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	var items []chat.MessageItem
	for _, p := range []string{"a", "b", "c", "d"} {
		items = append(items, f.finishedTurn(p)...)
	}
	items = append(items, f.user("u", "Q"), f.tool("t1", "ok", false), f.tool("t2", "ok", false))
	c := newFoldChat(f, 100, 4, items...)
	start, _ := c.list.VisibleItemIndices()
	require.Greater(t, start, c.indexInList(c.fold.summaries["du"]), "precondition: only the running turn is on screen")

	open, _ := c.ToggleAllFolds()
	require.True(t, open, "no folded turn on screen and one is closed, so A opens them")
	open, _ = c.ToggleAllFolds()
	require.False(t, open, "and the next press folds them again")
}

func TestChatTurnsAfterToggleAllFoldsStartFromConfig(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)
	c.ToggleAllFolds()

	c.AppendMessages(f.finishedTurn("y")...)

	require.Contains(t, listIDs(c), "xt1")
	require.NotContains(t, listIDs(c), "yt1", "a new turn starts as tui.expand_actions says")
}

func TestChatCopyAcrossAFoldCopiesOnlyVisibleText(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)
	c.mouseDownItem, c.mouseDownX, c.mouseDownY = 0, 0, 0
	c.mouseDragItem, c.mouseDragX, c.mouseDragY = c.list.Len()-1, 200, 0

	c.list.Render()
	got := c.HighlightContent()

	require.Contains(t, got, "Question x")
	require.Contains(t, got, "The answer for x.")
	require.NotContains(t, got, "out-x1", "folded output isn't copied")
}

func TestChatSelectingAFoldedItemOpensItsTurn(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)
	c.Focus()

	c.SetSelected(1)

	require.Equal(t, "xt1", c.SelectedItem().(chat.MessageItem).ID())
	require.Contains(t, listIDs(c), "xt1")

	c.ScrollToBottom()
	require.NotContains(t, listIDs(c), "xt1", "it folds again once following")
}

func TestChatRemovingAFoldedItemRefolds(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)

	c.RemoveMessage("xt1")

	require.Nil(t, c.MessageItem("xt1"))
	require.Contains(t, ansi.Strip(summaryAt(t, c, 2).Render(100)), "1 tool")
	requireIndexed(t, c)
}

func TestChatSummaryCountsABackgroundTaskThatEndsLater(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	call := message.ToolCall{ID: "task1", Name: "task", Input: `{"subagent_type":"fixer","description":"Fix","run_in_background":true}`, Finished: true}
	task := chat.NewAgentToolMessageItem(f.com.Styles, call, &message.ToolResult{ToolCallID: "task1", Content: "Started in the background"}, false)
	task.SetBackgroundChild(true, session.SubagentCallRunning, time.Time{})
	c := newFoldChat(f, 100, 40, f.user("u", "Q"), task, f.assistant("a", "Started it", message.FinishReasonEndTurn))
	s := summaryAt(t, c, 2)
	c.list.Render()
	require.NotContains(t, ansi.Strip(s.Render(100)), "failed")

	task.SetBackgroundChild(false, session.SubagentCallFailed, time.Unix(f.tick(), 0))

	require.Contains(t, ansi.Strip(c.list.Render()), "1 agent · 1 failed", "the line re-renders without a refold")
}

func TestChatMouseSelectionFollowsARefold(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, tallTurns(f)...)
	c.SetFollow(false)
	c.ScrollToTop()
	// Drag from the second turn's message to its summary line.
	from, to := c.indexInList(c.MessageItem("bu")), c.indexInList(c.fold.summaries["bu"])
	c.mouseDownItem, c.mouseDownX, c.mouseDownY = from, 0, 0
	c.mouseDragItem, c.mouseDragX, c.mouseDragY = to, 200, 0
	c.list.Render()
	before := c.HighlightContent()
	require.Contains(t, before, "Question b")

	c.SetSelected(1) // Opens the first turn above, shifting every index.
	c.list.Render()

	require.Equal(t, before, c.HighlightContent())
	require.Equal(t, c.indexInList(c.MessageItem("bu")), c.mouseDownItem)
}

func TestChatMouseSelectionOnAFoldedRowIsCleared(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)
	c.SetFollow(false)
	c.toggleTurn(c.fold.summaries["xu"])
	c.mouseDownItem, c.mouseDownX, c.mouseDownY = c.indexInList(c.MessageItem("xt1")), 0, 0
	c.mouseDragItem, c.mouseDragX, c.mouseDragY = c.indexInList(c.MessageItem("xa")), 200, 0
	require.True(t, c.HasHighlight())

	c.toggleTurn(c.fold.summaries["xu"])

	require.False(t, c.HasHighlight(), "a selection starting on a row now folded is dropped")
}

func TestChatClicksOnAFoldedLayout(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, tallTurns(f)...)
	c.SetFollow(false)
	c.ScrollToTop()
	c.Focus()
	s := c.fold.summaries["au"]

	handled, _ := c.HandleMouseDown(4, c.list.ItemRow(c.indexInList(s)))
	require.True(t, handled)
	require.Same(t, s, c.SelectedItem())
	handled, _ = c.HandleDelayedClick(DelayedClickMsg{ClickID: c.pendingClickID})
	require.True(t, handled)
	require.True(t, s.Expanded(), "a click on the summary line opens the turn")

	c.lastClickTime = time.Time{}
	next := c.indexInList(s) + 1
	handled, _ = c.HandleMouseDown(4, c.list.ItemRow(next))
	require.True(t, handled)
	require.Equal(t, "bu", c.SelectedItem().(chat.MessageItem).ID(), "a click on the row after it selects that row")
}

func TestChatStreamingIntoADrillInFolds(t *testing.T) {
	t.Parallel()

	m := newSplitTestUI()
	child := NewChat(m.com)
	child.SetSize(100, 40)
	m.drillStack = []drillInEntry{{sessionID: "child", chat: child}}
	m.appendSessionMessageToChat(child, message.Message{ID: "u", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "Task"}}})
	step := message.Message{ID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "t1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse},
	}}
	m.appendSessionMessageToChat(child, step)
	m.updateSessionMessageToChat(child, step)
	reply := message.Message{ID: "s2", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: ""}}}
	m.appendSessionMessageToChat(child, reply)
	reply.Parts = []message.ContentPart{message.TextContent{Text: "Done"}}

	m.updateSessionMessageToChat(child, reply)

	require.Equal(t, []string{"u", "s2", "u:turn-summary"}, listIDs(child))
	require.Empty(t, listIDs(m.chat), "the root chat is untouched")
}

// freshTurns rebuilds tallTurns' items, as a reload does.
func freshTurns() []chat.MessageItem { return tallTurns(newFoldFixture()) }

func TestChatReloadKeepsAnExpandedTurn(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, tallTurns(f)...)
	c.toggleTurn(c.fold.summaries["bu"])

	c.SetMessages(freshTurns()...)

	require.Contains(t, listIDs(c), "bt1", "the user's choice outlives the reload")
	require.NotContains(t, listIDs(c), "at1")
	require.True(t, c.fold.summaries["bu"].Expanded())
}

func TestChatRestoresABranchViewportByItem(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 8, tallTurns(f)...)
	c.SetFollow(false)
	c.Focus()
	c.toggleTurn(c.fold.summaries["bu"])
	c.selectListIndex(c.indexInList(c.fold.summaries["bu"]))
	c.list.SetScrollPosition(c.indexInList(c.MessageItem("bt1")), 0)
	c.ScrollBy(1)
	saved := c.branchViewport()
	top, line := c.list.ScrollPosition()
	topID := c.list.ItemAt(top).(chat.MessageItem).ID()

	c.SetMessages(freshTurns()...)
	c.restoreBranchViewport(saved)

	require.Equal(t, "bu:turn-summary", c.SelectedItem().(chat.MessageItem).ID(), "a summary line is found by its ID")
	newTop, newLine := c.list.ScrollPosition()
	require.Equal(t, topID, c.list.ItemAt(newTop).(chat.MessageItem).ID())
	require.Equal(t, line, newLine)
	require.False(t, c.Follow())
}

func TestChatRestoresABranchViewportByOffsetWhenItsItemsAreGone(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 8, tallTurns(f)...)
	saved := branchViewport{selectedID: "gone", selectedIndex: 0, topID: "gone", offset: 2}

	c.restoreBranchViewport(saved)

	require.Equal(t, 2, c.list.Offset())
	require.Equal(t, "au", c.SelectedItem().(chat.MessageItem).ID())
}

func TestChatOpensForARowAtTheBottomOfTheView(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	// Three rows: the message, a gap and the tool row, the view's last.
	c := newFoldChat(f, 100, 3, f.user("u", "Q"), f.tool("t1", "ok", false))
	c.SetFollow(false)
	c.ScrollToTop()

	c.AppendMessages(f.assistant("a", "Answer", ""))

	require.Contains(t, listIDs(c), "t1", "the last row on screen stays")
}

func TestChatTurnOpenForAReaderClosesOnceEndedAndOffScreen(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	items := []chat.MessageItem{f.user("u", "Q"), f.tool("t1", "ok", false)}
	c := newFoldChat(f, 100, 4, items...)
	c.SetFollow(false)
	c.ScrollToTop()
	reply := f.assistant("a", strings.Repeat("Answer line.\n\n", 10), "").(*chat.AssistantMessageItem)
	c.AppendMessages(reply)
	require.Contains(t, listIDs(c), "t1", "precondition: opened for the reader")

	c.list.SetScrollPosition(c.indexInList(reply), 2)
	c.Refold()
	require.Contains(t, listIDs(c), "t1", "still running: it stays open with its rows off screen")

	reply.SetMessage(f.msg("a", strings.Repeat("Answer line.\n\n", 10), message.FinishReasonEndTurn))
	c.Refold()
	require.NotContains(t, listIDs(c), "t1", "ended with its rows off screen: it folds")
	require.False(t, c.Follow())
}

func TestChatTurnOpenForAReaderStaysWhileItsRowsShow(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 10, f.user("u", "Q"), f.tool("t1", "ok", false))
	c.SetFollow(false)
	c.ScrollToTop()
	c.AppendMessages(f.assistant("a", "Answer", message.FinishReasonEndTurn))

	c.Refold()

	require.Contains(t, listIDs(c), "t1", "ended, but its rows are on screen")
}

func TestChatClosingAllFoldsClosesRowsOnScreen(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)
	c.ToggleAllFolds()
	c.SetFollow(false)
	c.ScrollToTop()
	require.Contains(t, listIDs(c), "xt1")

	c.ToggleAllFolds()

	require.NotContains(t, listIDs(c), "xt1", "the reader asked for folding")
}

func TestChatMouseSelectionOnARemovedItemIsCleared(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.user("u0", "First"), f.user("u1", "Second"))
	c.mouseDownItem, c.mouseDownX, c.mouseDownY = 0, 0, 0
	c.mouseDragItem, c.mouseDragX, c.mouseDragY = 1, 200, 0
	require.True(t, c.HasHighlight())

	c.RemoveMessage("u0")

	require.False(t, c.HasHighlight())
}

func TestChatSelectionFallsBackToANeighbour(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		selected, removed string
		want              string
	}{
		"the item before":          {selected: "u1", removed: "u1", want: "u0"},
		"the item after the first": {selected: "u0", removed: "u0", want: "u1"},
		"its own after a removal":  {selected: "u2", removed: "u0", want: "u2"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFoldFixture()
			c := newFoldChat(f, 100, 40, f.user("u0", "A"), f.user("u1", "B"), f.user("u2", "C"))
			c.Focus()
			c.selectListIndex(c.indexInList(c.MessageItem(tc.selected)))

			c.RemoveMessage(tc.removed)

			require.Equal(t, tc.want, c.SelectedItem().(chat.MessageItem).ID())
		})
	}
}

func TestChatNoSelectionStaysNone(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.user("u0", "A"), f.user("u1", "B"))
	c.list.SetSelected(-1)

	c.AppendMessages(f.user("u2", "C"))

	require.Nil(t, c.SelectedItem())
}

func TestChatExpandScrollsWhenTheReplyStartsJustBelowTheTop(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		scroll    int
		wantFirst bool
	}{
		// The reply starts on row 1 once expanded: the block ends on the
		// gap above it, wholly off screen.
		"block wholly above":    {scroll: 1, wantFirst: true},
		"block's end on screen": {scroll: 0, wantFirst: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFoldFixture()
			reply := f.msg("xa", "Answer line.\n\nAnother line.", message.FinishReasonEndTurn)
			items := []chat.MessageItem{
				f.user("xu", "Q"), f.tool("xt1", "one", false),
				chat.NewAssistantMessageItem(f.com.Styles, reply), f.info(reply),
			}
			items = append(items, f.finishedTurn("y")...)
			items = append(items, f.finishedTurn("z")...)
			items = append(items, f.finishedTurn("w")...)
			c := newFoldChat(f, 100, 10, items...)
			c.SetFollow(false)
			c.ScrollToTop()
			// The view starts on the message (0) or on the gap after it (1).
			c.list.SetScrollPosition(0, tc.scroll)
			s := c.fold.summaries["xu"]

			c.toggleTurn(s)

			top, line := c.list.ScrollPosition()
			if tc.wantFirst {
				require.Equal(t, "xt1", c.list.ItemAt(top).(chat.MessageItem).ID())
				require.Zero(t, line)
				return
			}
			require.Equal(t, 2, c.list.ItemRow(c.indexInList(c.MessageItem("xa"))), "the line kept its row; the folded row shows above the reply")
		})
	}
}

func TestChatIndexBounds(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)
	c.Focus()
	c.SelectFirst()

	require.Nil(t, c.ItemAt(c.Len()))
	require.Nil(t, c.ItemAt(-1))
	require.NotNil(t, c.ItemAt(c.Len()-1))
	c.SetSelected(c.Len())
	require.Nil(t, c.SelectedItem(), "past the end selects nothing")
}

func TestChatReadsExpandActionsFromConfig(t *testing.T) {
	t.Parallel()

	com := common.DefaultCommon(&testWorkspace{cfg: &config.Config{Options: &config.Options{TUI: &config.TUIOptions{ExpandActions: true}}}})
	require.True(t, NewChat(com).startOpen)
	require.False(t, NewChat(common.DefaultCommon(&testWorkspace{cfg: &config.Config{}})).startOpen)
	require.False(t, NewChat(common.DefaultCommon(nil)).startOpen)
}

func TestChatReadsExpandActionsAgainForEachSession(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	cfg := &config.Config{Options: &config.Options{TUI: &config.TUIOptions{}}}
	f.com = common.DefaultCommon(&testWorkspace{cfg: cfg})
	c := newFoldChat(f, 100, 40, f.finishedTurn("x")...)
	require.NotContains(t, listIDs(c), "xt1")

	cfg.Options.TUI.ExpandActions = true
	c.SetMessages(f.finishedTurn("y")...)
	require.Contains(t, listIDs(c), "yt1", "a loaded session starts as the config now says")

	cfg.Options.TUI.ExpandActions = false
	c.ClearMessages()
	c.AppendMessages(f.finishedTurn("z")...)
	require.NotContains(t, listIDs(c), "zt1", "so does a new one")
}

func TestChatExpandActionsStartsTurnsOpenAndEnterClosesOne(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	f.com = common.DefaultCommon(&testWorkspace{cfg: &config.Config{Options: &config.Options{TUI: &config.TUIOptions{ExpandActions: true}}}})
	c := newFoldChat(f, 100, 40, append(f.finishedTurn("x"), f.finishedTurn("y")...)...)
	require.Equal(t, []string{
		"xu", "xt1", "xt2", "xa", "xu:turn-summary",
		"yu", "yt1", "yt2", "ya", "yu:turn-summary",
	}, listIDs(c))

	c.toggleTurn(c.fold.summaries["xu"])

	require.Equal(t, []string{"xu", "xa", "xu:turn-summary", "yu", "yt1", "yt2", "ya", "yu:turn-summary"}, listIDs(c))
}

func TestChatListShows(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	a, b := f.user("a", "A"), f.user("b", "B")
	c := newFoldChat(f, 100, 40, a, b)

	require.True(t, c.listShows([]list.Item{a, b}))
	require.False(t, c.listShows([]list.Item{a}), "a different length")
	require.False(t, c.listShows([]list.Item{b, a}), "a different order")
}

func TestChatRestoresABranchViewportAtTheTop(t *testing.T) {
	t.Parallel()

	f := newFoldFixture()
	c := newFoldChat(f, 100, 8, tallTurns(f)...)
	c.Focus()

	c.restoreBranchViewport(branchViewport{selectedID: "au", selectedIndex: 3, topID: "au", topLine: 1, offset: 5})

	require.Equal(t, "au", c.SelectedItem().(chat.MessageItem).ID())
	top, line := c.list.ScrollPosition()
	require.Equal(t, []int{0, 1}, []int{top, line})

	c.restoreBranchViewport(branchViewport{selectedID: "zz:turn-summary", selectedIndex: 2, topID: "zz:turn-summary", offset: 0})
	require.Equal(t, "au:turn-summary", c.SelectedItem().(chat.MessageItem).ID(), "a summary that's gone falls back to the index")
}
