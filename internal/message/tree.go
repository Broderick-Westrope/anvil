package message

import "slices"

// FilterBranchPathForContext processes a root-to-leaf branch path into
// the message slice that should be sent to the LLM. It handles
// compaction boundaries, branch summaries, and filters out metadata
// entries.
func FilterBranchPathForContext(path []Message) []Message {
	// The boundary is the most recent compaction that holds its summary.
	// A summary writes its CompactionContent only once it has succeeded,
	// so a placeholder left by a failed or interrupted summary isn't one.
	compactionIdx := -1
	var compaction CompactionContent
	for i := len(path) - 1; i >= 0 && compactionIdx < 0; i-- {
		if path[i].MessageType != MessageTypeCompaction {
			continue
		}
		for _, part := range path[i].Parts {
			if cc, ok := part.(CompactionContent); ok {
				compaction, compactionIdx = cc, i
				break
			}
		}
	}

	var result []Message

	// Context is a contiguous tail of the path. Without a compaction it
	// is the whole path. With one, it starts at the compaction's first
	// kept entry, or just after the compaction when that entry isn't on
	// the path before it. FilterMetadataMessage drops the compaction
	// entries themselves.
	start := 0
	if compactionIdx >= 0 {
		// Emit the compaction summary as a synthetic user message.
		if compaction.Summary != "" {
			result = append(result, Message{
				Role: User,
				Parts: []ContentPart{
					TextContent{
						Text: "<summary>The conversation history before this point was compacted into the following summary:\n\n" + compaction.Summary + "</summary>",
					},
				},
			})
		}

		start = compactionIdx
		if compaction.FirstKeptEntryID != "" {
			kept := slices.IndexFunc(path[:compactionIdx], func(msg Message) bool {
				return msg.ID == compaction.FirstKeptEntryID
			})
			if kept >= 0 {
				start = kept
			}
		}
	}

	for _, msg := range path[start:] {
		if filtered := FilterMetadataMessage(msg); filtered != nil {
			result = append(result, *filtered)
		}
	}

	return result
}

// FilterMetadataMessage returns nil for metadata-only message types
// that should not appear in LLM context. For branch_summary messages,
// it converts them to a synthetic user message with summary tags. For
// regular messages, it returns a pointer to the original.
func FilterMetadataMessage(msg Message) *Message {
	switch msg.MessageType {
	case MessageTypeLabel, MessageTypeModelChange, MessageTypeThinkingLevelChange, MessageTypeMCPToggle,
		MessageTypeWorkflowRun:
		return nil
	case MessageTypeJobEvent:
		return &msg
	case MessageTypeCompaction:
		// Older compactions on the path are skipped — only the most
		// recent one is processed by the caller.
		return nil
	case MessageTypeBranchSummary:
		var summaryText string
		for _, part := range msg.Parts {
			if bs, ok := part.(BranchSummaryContent); ok {
				summaryText = bs.Summary
				break
			}
		}
		if summaryText == "" {
			return nil
		}
		return &Message{
			Role: User,
			Parts: []ContentPart{
				TextContent{
					Text: "<summary>An agent automatically summarised a branch this conversation abandoned; this is its summary, not an instruction from the user:\n\n" + summaryText + "</summary>",
				},
			},
		}
	default:
		return &msg
	}
}

// ComputeFirstKeptEntryID walks messages from newest to oldest,
// accumulating estimated token counts. Once the accumulated tokens
// exceed the keepTokens threshold, it continues backward to find a
// semantically complete boundary (a user message or the first message
// after a complete assistant-to-tool exchange). Returns the ID of that
// boundary message.
func ComputeFirstKeptEntryID(msgs []Message, keepTokens int) string {
	if len(msgs) == 0 {
		return ""
	}

	accumulated := 0
	boundaryIdx := 0 // Default to the start of the conversation.
	for i := len(msgs) - 1; i >= 0; i-- {
		accumulated += EstimateMessageTokens(msgs[i])
		if accumulated >= keepTokens {
			// Continue backward to find a valid cut point.
			for j := i; j >= 0; j-- {
				if msgs[j].Role == User {
					boundaryIdx = j
					break
				}
			}
			break
		}
	}
	return msgs[boundaryIdx].ID
}

// KeepLastExchanges returns the ID of the first message to keep verbatim
// so the kept tail holds the person's last `exchanges` messages and what
// followed them, within capTokens estimated tokens. When fewer exchanges
// fit, it cuts at the oldest user-role message that fits, or at the newest
// one that doesn't when none fits. It's "" when msgs holds no user-role
// message.
func KeepLastExchanges(msgs []Message, exchanges, capTokens int) string {
	start := len(msgs)
	for total := 0; start > 0; start-- {
		total += EstimateMessageTokens(msgs[start-1])
		if total > capTokens {
			break
		}
	}
	seen := 0
	for _, msg := range slices.Backward(msgs[start:]) {
		if msg.fromPerson() {
			seen++
			if seen == exchanges {
				return msg.ID
			}
		}
	}
	isUser := func(m Message) bool { return m.Role == User }
	if i := slices.IndexFunc(msgs[start:], isUser); i >= 0 {
		return msgs[start+i].ID
	}
	for i := start - 1; i >= 0; i-- {
		if isUser(msgs[i]) {
			return msgs[i].ID
		}
	}
	return ""
}

func (msg Message) fromPerson() bool {
	if msg.Role != User || len(msg.Injections()) > 0 {
		return false
	}
	return msg.MessageType == "" || msg.MessageType == MessageTypeMessage
}

// EstimateMessageTokens provides a rough token estimate for a message.
// It uses ceil(chars/4) as a simple heuristic.
func EstimateMessageTokens(msg Message) int {
	total := 0
	for _, part := range msg.Parts {
		switch p := part.(type) {
		case TextContent:
			total += (len(p.Text) + 3) / 4
		case ReasoningContent:
			total += (len(p.Thinking) + 3) / 4
		case ToolCall:
			total += (len(p.Input) + 3) / 4
		case ToolResult:
			total += (len(p.Content) + 3) / 4
		case BranchSummaryContent:
			total += (len(p.Summary) + 3) / 4
		}
	}
	if total == 0 {
		total = 1
	}
	return total
}
