package chat

import (
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/message"
)

// TurnFold is one turn of a chat that has actions to fold: the items
// between the turn's first item and its reply, the latest assistant text,
// or for a silent wake the whole turn.
type TurnFold struct {
	// Key identifies the turn across changes: its first item's ID.
	Key string
	// Start and End bound the turn's items, items[Start:End].
	Start, End int
	// Reply and ReplyEnd bound the reply's nodes, items[Reply:ReplyEnd]:
	// its text and the diagrams it was split around. A silent wake has no
	// reply, and both are End.
	Reply, ReplyEnd int
	// Footer reports that the reply's model footer directly follows it, at
	// items[ReplyEnd].
	Footer bool
	// Ended reports whether the turn's run is over: a later turn started,
	// or its last assistant message finished on anything but tool use.
	Ended bool
	// Silent reports a wake turn that ended without writing anything: it
	// started from a notice, holds no message from a person, and finished
	// with no text. The whole turn folds, its notice too, so handled
	// background updates don't pad the chat.
	Silent bool
}

// FoldedRange bounds the items the fold hides, items[from:to].
func (f TurnFold) FoldedRange() (from, to int) {
	if f.Silent {
		return f.Start, f.End
	}
	return f.Start + 1, f.Reply
}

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
	turnRoleCompaction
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
	case *CompactionItem:
		return turnRoleCompaction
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
	case *CompactionItem:
		return item.message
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
	case turnRoleHuman, turnRoleCompaction:
		return true
	case turnRoleInjected:
		return !continuesRun(prev)
	}
	return false
}

// FoldTurns splits items into turns and returns those with something to
// fold, in order. A turn's reply is its latest assistant text, never a
// compaction summary; everything between the turn's first item and the
// reply folds, and nothing after the reply does. A silent wake, which has
// no reply, folds whole.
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

// RunningTurn is where the last turn starts, items[start:], when its run
// hasn't ended. Its key is items[start].ID().
func RunningTurn(items []MessageItem) (start int, ok bool) {
	for i := 1; i < len(items); i++ {
		if startsTurn(items[i-1], items[i]) {
			start = i
		}
	}
	if len(items) == 0 || runEnded(items[start:]) {
		return 0, false
	}
	return start, true
}

// foldTurn is the fold of the turn items[start:end], or false when it has
// nothing to fold.
func foldTurn(items []MessageItem, start, end int) (TurnFold, bool) {
	// Items before the chat's first message, as in a drill-in that starts
	// mid-session, aren't a run.
	if role := roleOf(items[start]); role != turnRoleHuman && role != turnRoleInjected {
		return TurnFold{}, false
	}
	turn := items[start:end]
	latest := latestReply(turn)
	if latest == -1 {
		if silentWake(turn) {
			return TurnFold{Key: turn[0].ID(), Start: start, End: end, Reply: end, ReplyEnd: end, Ended: true, Silent: true}, true
		}
		return TurnFold{}, false
	}
	replyID := assistantMessageOf(turn[latest]).ID
	nodeOfReply := func(item MessageItem) bool {
		msg := assistantMessageOf(item)
		return msg != nil && msg.ID == replyID
	}
	// The reply's nodes sit together; its head is the first. Nothing folds
	// unless something sits between the turn's first item and the head.
	reply := slices.IndexFunc(turn, nodeOfReply)
	if reply < 2 {
		return TurnFold{}, false
	}
	replyEnd := reply + 1
	for replyEnd < len(turn) && nodeOfReply(turn[replyEnd]) {
		replyEnd++
	}
	f := TurnFold{
		Key: turn[0].ID(), Start: start, End: end,
		Reply: start + reply, ReplyEnd: start + replyEnd,
		Ended: end < len(items) || runEnded(turn),
	}
	if replyEnd < len(turn) {
		if info, ok := turn[replyEnd].(*AssistantInfoItem); ok && info.message.ID == replyID {
			f.Footer = true
		}
	}
	return f, true
}

// silentWake reports whether turn, which has no reply, is a wake that
// ended on end_turn: it starts with a notice, holds no message from a
// person and no compaction, and ends on its last message's footer, which an
// error, cancel or unfinished run doesn't get. A run a hook halted ends on
// end_turn too; its blocked row still shows in the line's counts.
func silentWake(turn []MessageItem) bool {
	if _, ok := turn[0].(*JobEventMessageItem); !ok {
		return false
	}
	if _, ok := turn[len(turn)-1].(*AssistantInfoItem); !ok {
		return false
	}
	for _, item := range turn {
		if _, ok := item.(*UserMessageItem); ok {
			return false
		}
		if msg := assistantMessageOf(item); msg != nil && msg.MessageType == message.MessageTypeCompaction {
			return false
		}
	}
	return true
}

// latestReply is the index of turn's latest node that can be its reply:
// an assistant message with text, never a compaction summary. It's -1 when
// there's none.
func latestReply(turn []MessageItem) int {
	for i, item := range slices.Backward(turn) {
		msg := assistantMessageOf(item)
		if msg != nil && msg.MessageType != message.MessageTypeCompaction && strings.TrimSpace(msg.Content().Text) != "" {
			return i
		}
	}
	return -1
}

// runEnded reports whether the last assistant message in items finished
// on anything but tool use.
func runEnded(items []MessageItem) bool {
	for _, item := range slices.Backward(items) {
		if msg := assistantMessageOf(item); msg != nil {
			reason := msg.FinishReason()
			return reason != "" && reason != message.FinishReasonToolUse
		}
	}
	return false
}
