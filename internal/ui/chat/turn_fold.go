package chat

import (
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/message"
)

// TurnFold is one turn of a chat that has actions to fold: the items
// between the turn's first item and its reply, the latest assistant text.
type TurnFold struct {
	// Key identifies the turn across changes: its first item's ID.
	Key string
	// Start and End bound the turn's items, items[Start:End].
	Start, End int
	// Reply and ReplyEnd bound the reply's nodes, items[Reply:ReplyEnd]:
	// its text and the diagrams it was split around.
	Reply, ReplyEnd int
	// Footer is the index of the reply's model footer when it directly
	// follows the reply, or -1.
	Footer int
	// Ended reports whether the turn's run is over: a later turn started,
	// or its last assistant message finished on anything but tool use.
	Ended bool
}

// FoldedRange bounds the items the fold hides, items[from:to].
func (f TurnFold) FoldedRange() (from, to int) { return f.Start + 1, f.Reply }

// turnRole is how an item takes part in deciding where turns start.
type turnRole int

const (
	turnRoleOther turnRole = iota
	// turnRoleHuman always starts a turn.
	turnRoleHuman
	// turnRoleInjected joins the run before it when that run is still
	// going, and otherwise starts one.
	turnRoleInjected
	turnRoleAssistant
	turnRoleTool
)

// roleOf is item's turn role.
func roleOf(item MessageItem) turnRole {
	switch item := item.(type) {
	case *BranchSummaryItem, *WorkflowTurnMessageItem:
		return turnRoleHuman
	case *UserMessageItem:
		if item.message.MessageType == message.MessageTypeSubagentInjection || len(item.message.Injections()) > 0 {
			return turnRoleInjected
		}
		return turnRoleHuman
	case *JobEventMessageItem:
		return turnRoleInjected
	case *AssistantMessageItem, *DiagramItem:
		return turnRoleAssistant
	case ToolMessageItem:
		return turnRoleTool
	}
	return turnRoleOther
}

// assistantMessageOf is the message an assistant node shows, or nil.
func assistantMessageOf(item MessageItem) *message.Message {
	switch item := item.(type) {
	case *AssistantMessageItem:
		return item.message
	case *DiagramItem:
		return item.message
	}
	return nil
}

// continuesRun reports whether a run is still going after prev, so an
// injected item after it joins that run: prev is user-role, a tool row,
// or an assistant message that finished calling tools. Anything else,
// including a message with no finish part, ends the run.
func continuesRun(prev MessageItem) bool {
	switch roleOf(prev) {
	case turnRoleHuman, turnRoleInjected, turnRoleTool:
		return true
	case turnRoleAssistant:
		return assistantMessageOf(prev).FinishReason() == message.FinishReasonToolUse
	}
	return false
}

// startsTurn reports whether item, after prev, starts a turn.
func startsTurn(prev, item MessageItem) bool {
	switch roleOf(item) {
	case turnRoleHuman:
		return true
	case turnRoleInjected:
		return !continuesRun(prev)
	}
	return false
}

// FoldTurns splits items into turns and returns those with something to
// fold, in order. A turn's reply is its latest assistant text, never a
// compaction summary; everything between the turn's first item and the
// reply folds, and nothing after the reply does.
func FoldTurns(items []MessageItem) []TurnFold {
	var folds []TurnFold
	start := 0
	for i := 1; i <= len(items); i++ {
		if i < len(items) && !startsTurn(items[i-1], items[i]) {
			continue
		}
		if f, ok := foldTurn(items, start, i); ok {
			folds = append(folds, f)
		}
		start = i
	}
	return folds
}

// foldTurn is the fold of the turn items[start:end], or false when it has
// nothing to fold.
func foldTurn(items []MessageItem, start, end int) (TurnFold, bool) {
	// Items before the chat's first message, as in a drill-in that starts
	// mid-session, aren't a run.
	if role := roleOf(items[start]); role != turnRoleHuman && role != turnRoleInjected {
		return TurnFold{}, false
	}
	reply := -1
	var replyID string
	for j := end - 1; j > start+1; j-- {
		msg := assistantMessageOf(items[j])
		if msg == nil || msg.MessageType == message.MessageTypeCompaction || strings.TrimSpace(msg.Content().Text) == "" {
			continue
		}
		reply, replyID = j, msg.ID
		break
	}
	if reply < 0 {
		return TurnFold{}, false
	}
	nodeOfReply := func(k int) bool {
		msg := assistantMessageOf(items[k])
		return msg != nil && msg.ID == replyID
	}
	for reply > start && nodeOfReply(reply-1) {
		reply--
	}
	if reply <= start+1 {
		return TurnFold{}, false
	}
	replyEnd := reply + 1
	for replyEnd < end && nodeOfReply(replyEnd) {
		replyEnd++
	}
	f := TurnFold{
		Key: items[start].ID(), Start: start, End: end,
		Reply: reply, ReplyEnd: replyEnd, Footer: -1,
		Ended: end < len(items) || runEnded(items[start:end]),
	}
	if replyEnd < end {
		if info, ok := items[replyEnd].(*AssistantInfoItem); ok && info.message.ID == replyID {
			f.Footer = replyEnd
		}
	}
	return f, true
}

// runEnded reports whether the last assistant message in items finished
// on anything but tool use.
func runEnded(items []MessageItem) bool {
	for i := len(items) - 1; i >= 0; i-- {
		if msg := assistantMessageOf(items[i]); msg != nil {
			reason := msg.FinishReason()
			return reason != "" && reason != message.FinishReasonToolUse
		}
	}
	return false
}
