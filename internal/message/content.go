package message

import (
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"github.com/Broderick-Westrope/anvil/internal/stringext"
)

type MessageRole string

const (
	Assistant MessageRole = "assistant"
	User      MessageRole = "user"
	System    MessageRole = "system"
	Tool      MessageRole = "tool"
)

// mediaLoadFailedPlaceholder is the text substituted for image data that
// cannot be decoded during session replay.
const mediaLoadFailedPlaceholder = "[Image data could not be loaded]"

type FinishReason string

const (
	FinishReasonEndTurn   FinishReason = "end_turn"
	FinishReasonMaxTokens FinishReason = "max_tokens"
	FinishReasonToolUse   FinishReason = "tool_use"
	FinishReasonCanceled  FinishReason = "canceled"
	FinishReasonError     FinishReason = "error"
	// FinishReasonContentFilter is a provider safety/refusal stop
	// (Anthropic stop_reason=refusal, OpenAI content_filter, etc.).
	// The TUI renders this as a REFUSED banner rather than a silent
	// empty turn.
	FinishReasonContentFilter FinishReason = "content_filter"

	// Should never happen.
	FinishReasonUnknown FinishReason = "unknown"
)

// MessageType classifies messages within the conversation tree.
type MessageType string

const (
	MessageTypeMessage             MessageType = "message"
	MessageTypeCompaction          MessageType = "compaction"
	MessageTypeBranchSummary       MessageType = "branch_summary"
	MessageTypeLabel               MessageType = "label"
	MessageTypeModelChange         MessageType = "model_change"
	MessageTypeThinkingLevelChange MessageType = "thinking_level_change"
	// MessageTypeMCPToggle is kept so old sessions' lazy MCP toggles
	// decode and stay out of context (ADR 0008).
	MessageTypeMCPToggle MessageType = "mcp_toggle"
	// MessageTypeWorkflowRun marks where a workflow run started in the
	// session that invoked it. The UI shows it as the run's node.
	MessageTypeWorkflowRun MessageType = "workflow_run"
	// MessageTypeJobEvent is a user-role notice about background job
	// events. It is sent to the model like any user message.
	MessageTypeJobEvent MessageType = "job_event"
	// MessageTypeSubagentInjection is a user-role message injected into a
	// running subagent by a human, the orchestrator or the harness. It is
	// sent to the model like any user message, and its InjectionContent
	// parts record where it came from.
	MessageTypeSubagentInjection MessageType = "subagent_injection"
)

type ContentPart interface {
	isPart()
}

type ReasoningContent struct {
	Thinking         string                             `json:"thinking"`
	Signature        string                             `json:"signature"`
	ThoughtSignature string                             `json:"thought_signature"` // Used for google
	ToolID           string                             `json:"tool_id"`           // Used for openrouter google models
	ResponsesData    *openai.ResponsesReasoningMetadata `json:"responses_data"`
	StartedAt        int64                              `json:"started_at,omitempty"`
	FinishedAt       int64                              `json:"finished_at,omitempty"`
}

func (tc ReasoningContent) String() string {
	return tc.Thinking
}
func (ReasoningContent) isPart() {}

type TextContent struct {
	Text string `json:"text"`
}

func (tc TextContent) String() string {
	return tc.Text
}

func (TextContent) isPart() {}

type ImageURLContent struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

func (iuc ImageURLContent) String() string {
	return iuc.URL
}

func (ImageURLContent) isPart() {}

type BinaryContent struct {
	Path     string
	MIMEType string
	Data     []byte
}

func (bc BinaryContent) String(p catwalk.InferenceProvider) string {
	base64Encoded := base64.StdEncoding.EncodeToString(bc.Data)
	if p == catwalk.InferenceProviderOpenAI {
		return "data:" + bc.MIMEType + ";base64," + base64Encoded
	}
	return base64Encoded
}

func (BinaryContent) isPart() {}

type ToolCall struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Input            string `json:"input"`
	ProviderExecuted bool   `json:"provider_executed"`
	Finished         bool   `json:"finished"`
	// StartedAt is when the tool began running, in Unix milliseconds, or
	// zero when unknown. It is for display only and never reaches the
	// model.
	StartedAt int64 `json:"started_at,omitempty"`
}

func (ToolCall) isPart() {}

// MediaPlaceholder is the text of a tool result that returned media of type
// mimeType and no text of its own, so the result says what it carries.
func MediaPlaceholder(mimeType string) string {
	return "Loaded " + mimeType + " content"
}

type ToolResult struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Content    string `json:"content"`
	Data       string `json:"data"`
	MIMEType   string `json:"mime_type"`
	Metadata   string `json:"metadata"`
	IsError    bool   `json:"is_error"`
	// FinishedAt is when the result was recorded, in Unix milliseconds, or
	// zero when unknown. It is for display only and never reaches the
	// model.
	FinishedAt int64 `json:"finished_at,omitempty"`
}

func (ToolResult) isPart() {}

type Finish struct {
	Reason  FinishReason `json:"reason"`
	Time    int64        `json:"time"`
	Message string       `json:"message,omitempty"`
	Details string       `json:"details,omitempty"`
}

func (Finish) isPart() {}

// CompactionContent stores metadata for a compaction entry.
type CompactionContent struct {
	Summary          string `json:"summary"`
	FirstKeptEntryID string `json:"first_kept_entry_id"`
	TokensBefore     int    `json:"tokens_before"`
	TokensAfter      int    `json:"tokens_after,omitempty"`
}

func (CompactionContent) isPart() {}

// BranchSummaryContent stores metadata for a branch summary entry.
type BranchSummaryContent struct {
	Summary string `json:"summary"`
	FromID  string `json:"from_id"`
	// ChildSessionID is the session the summarizer agent ran in.
	ChildSessionID string `json:"child_session_id,omitempty"`
	// Agent is the summarizer agent's name.
	Agent string `json:"agent,omitempty"`
	// Ledger is what the abandoned branch's tool calls did, extracted
	// in code. Later summaries carry it forward.
	Ledger BranchLedger `json:"ledger,omitzero"`
}

// BranchLedger records the effects of an abandoned branch's tool calls.
type BranchLedger struct {
	// Modified lists files a successful edit or write changed.
	Modified []string `json:"modified,omitempty"`
	// Read lists files viewed but not modified.
	Read []string `json:"read,omitempty"`
	// Events are state-changing commands, in the order they ran.
	Events []LedgerEvent `json:"events,omitempty"`
}

// LedgerStatus is how a recorded tool call ended.
type LedgerStatus string

const (
	LedgerSucceeded LedgerStatus = "succeeded"
	LedgerFailed    LedgerStatus = "failed"
	LedgerDenied    LedgerStatus = "denied"
	// LedgerUnknown means no result was recorded, or the command moved to
	// a background job.
	LedgerUnknown LedgerStatus = "unknown"
)

// LedgerEvent is one state-changing command from an abandoned branch.
type LedgerEvent struct {
	Tool    string       `json:"tool"`
	Command string       `json:"command"`
	Dir     string       `json:"dir,omitempty"`
	Status  LedgerStatus `json:"status"`
	// Refs are commit SHAs and URLs the command printed.
	Refs []string `json:"refs,omitempty"`
}

func (BranchSummaryContent) isPart() {}

// LabelContent stores metadata for a label entry.
type LabelContent struct {
	TargetID string `json:"target_id"`
	Label    string `json:"label"`
}

func (LabelContent) isPart() {}

// ModelChangeContent stores metadata for a model change entry.
type ModelChangeContent struct {
	Provider string `json:"provider"`
	ModelID  string `json:"model_id"`
}

func (ModelChangeContent) isPart() {}

// ThinkingLevelChangeContent stores metadata for a thinking level change entry.
type ThinkingLevelChangeContent struct {
	ThinkingLevel string `json:"thinking_level"`
}

func (ThinkingLevelChangeContent) isPart() {}

// MCPToggleContent is the part of an old MCPToggle message. It is kept
// only so old sessions decode (ADR 0008).
type MCPToggleContent struct {
	ServerName string `json:"server_name"`
	Enabled    bool   `json:"enabled"`
}

func (MCPToggleContent) isPart() {}

// WorkflowRunContent identifies the workflow run a workflow_run marker
// stands for.
type WorkflowRunContent struct {
	RunID   string `json:"run_id"`
	Command string `json:"command"`
	Input   string `json:"input"`
}

func (WorkflowRunContent) isPart() {}

type Message struct {
	ID              string
	Role            MessageRole
	SessionID       string
	Parts           []ContentPart
	Model           string
	Provider        string
	ParentMessageID string
	MessageType     MessageType
	CreatedAt       int64
	UpdatedAt       int64
	// Revision orders the snapshots the message service publishes: a later
	// state of a message always has a higher revision, even when it's
	// published first. It is assigned under the service's lock when the
	// state is taken, never stored, and zero on messages read from the
	// database.
	Revision uint64

	// textAccum and thinkingAccum are amortized accumulation buffers
	// for AppendContent / AppendReasoningContent. Without them every
	// streamed delta re-copies the entire accumulated string (O(n²)
	// over a stream — ~8GB of transient allocation for a 900KB
	// message at 50-byte deltas, multiplied by concurrent subagent
	// streams). strings.Builder only ever appends, so strings
	// returned by String() before later writes remain valid and
	// immutable. Clone drops the pointers: a clone appending through
	// a shared builder would interleave with the original.
	textAccum     *strings.Builder
	thinkingAccum *strings.Builder
}

func (m *Message) Content() TextContent {
	for _, part := range m.Parts {
		if c, ok := part.(TextContent); ok {
			return c
		}
	}
	return TextContent{}
}

func (m *Message) ReasoningContent() ReasoningContent {
	for _, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			return c
		}
	}
	return ReasoningContent{}
}

func (m *Message) ImageURLContent() []ImageURLContent {
	imageURLContents := make([]ImageURLContent, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ImageURLContent); ok {
			imageURLContents = append(imageURLContents, c)
		}
	}
	return imageURLContents
}

func (m *Message) BinaryContent() []BinaryContent {
	binaryContents := make([]BinaryContent, 0)
	for _, part := range m.Parts {
		if c, ok := part.(BinaryContent); ok {
			binaryContents = append(binaryContents, c)
		}
	}
	return binaryContents
}

func (m *Message) ToolCalls() []ToolCall {
	toolCalls := make([]ToolCall, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			toolCalls = append(toolCalls, c)
		}
	}
	return toolCalls
}

func (m *Message) ToolResults() []ToolResult {
	toolResults := make([]ToolResult, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ToolResult); ok {
			toolResults = append(toolResults, c)
		}
	}
	return toolResults
}

func (m *Message) IsFinished() bool {
	for _, part := range m.Parts {
		if _, ok := part.(Finish); ok {
			return true
		}
	}
	return false
}

// LandedCompaction returns the summary of a compaction whose summary
// succeeded. It's false for any other message, and for a compaction still
// being written or one whose summary failed, which cut nothing.
func (m *Message) LandedCompaction() (CompactionContent, bool) {
	if m.MessageType != MessageTypeCompaction {
		return CompactionContent{}, false
	}
	for _, part := range m.Parts {
		if c, ok := part.(CompactionContent); ok {
			return c, true
		}
	}
	return CompactionContent{}, false
}

func (m *Message) FinishPart() *Finish {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return &c
		}
	}
	return nil
}

func (m *Message) FinishReason() FinishReason {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return c.Reason
		}
	}
	return ""
}

// IsErrorLike reports whether the message finished with an error-style
// banner (a real error or a provider safety refusal). The TUI renders
// both through the same banner path.
func (m *Message) IsErrorLike() bool {
	switch m.FinishReason() {
	case FinishReasonError, FinishReasonContentFilter:
		return true
	}
	return false
}

func (m *Message) IsThinking() bool {
	if m.ReasoningContent().Thinking != "" && m.Content().Text == "" && !m.IsFinished() {
		return true
	}
	return false
}

func (m *Message) AppendContent(delta string) {
	found := false
	for i, part := range m.Parts {
		if c, ok := part.(TextContent); ok {
			if m.textAccum == nil || m.textAccum.Len() != len(c.Text) {
				// The buffer does not reflect the current text (message
				// loaded from DB, cloned, or reset): rebuild it once.
				m.textAccum = &strings.Builder{}
				m.textAccum.WriteString(c.Text)
			}
			m.textAccum.WriteString(delta)
			m.Parts[i] = TextContent{Text: m.textAccum.String()}
			found = true
		}
	}
	if !found {
		m.textAccum = &strings.Builder{}
		m.textAccum.WriteString(delta)
		m.Parts = append(m.Parts, TextContent{Text: m.textAccum.String()})
	}
}

func (m *Message) AppendReasoningContent(delta string) {
	found := false
	for i, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			if m.thinkingAccum == nil || m.thinkingAccum.Len() != len(c.Thinking) {
				m.thinkingAccum = &strings.Builder{}
				m.thinkingAccum.WriteString(c.Thinking)
			}
			m.thinkingAccum.WriteString(delta)
			c.Thinking = m.thinkingAccum.String()
			m.Parts[i] = c
			found = true
		}
	}
	if !found {
		m.thinkingAccum = &strings.Builder{}
		m.thinkingAccum.WriteString(delta)
		m.Parts = append(m.Parts, ReasoningContent{
			Thinking:  m.thinkingAccum.String(),
			StartedAt: time.Now().Unix(),
		})
	}
}

func (m *Message) AppendThoughtSignature(signature string, toolCallID string) {
	for i, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			m.Parts[i] = ReasoningContent{
				Thinking:         c.Thinking,
				ThoughtSignature: c.ThoughtSignature + signature,
				ToolID:           toolCallID,
				Signature:        c.Signature,
				StartedAt:        c.StartedAt,
				FinishedAt:       c.FinishedAt,
			}
			return
		}
	}
	m.Parts = append(m.Parts, ReasoningContent{ThoughtSignature: signature})
}

func (m *Message) AppendReasoningSignature(signature string) {
	for i, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			c.Signature += signature
			m.Parts[i] = c
			return
		}
	}
	m.Parts = append(m.Parts, ReasoningContent{Signature: signature})
}

func (m *Message) SetReasoningResponsesData(data *openai.ResponsesReasoningMetadata) {
	for i, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			c.ResponsesData = data
			m.Parts[i] = c
			return
		}
	}
}

func (m *Message) FinishThinking() {
	for i, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			if c.FinishedAt == 0 {
				c.FinishedAt = time.Now().Unix()
				m.Parts[i] = c
			}
			return
		}
	}
}

func (m *Message) ThinkingDuration() time.Duration {
	reasoning := m.ReasoningContent()
	if reasoning.StartedAt == 0 {
		return 0
	}

	endTime := reasoning.FinishedAt
	if endTime == 0 {
		endTime = time.Now().Unix()
	}

	return time.Duration(endTime-reasoning.StartedAt) * time.Second
}

func (m *Message) FinishToolCall(toolCallID string) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == toolCallID {
				m.Parts[i] = ToolCall{
					ID:       c.ID,
					Name:     c.Name,
					Input:    c.Input,
					Finished: true,
				}
				return
			}
		}
	}
}

func (m *Message) AppendToolCallInput(toolCallID string, inputDelta string) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == toolCallID {
				m.Parts[i] = ToolCall{
					ID:       c.ID,
					Name:     c.Name,
					Input:    c.Input + inputDelta,
					Finished: c.Finished,
				}
				return
			}
		}
	}
}

func (m *Message) AddToolCall(tc ToolCall) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == tc.ID {
				m.Parts[i] = tc
				return
			}
		}
	}
	m.Parts = append(m.Parts, tc)
}

// MarkToolCallStarted records when the tool call began running. It
// reports whether the message holds a tool call with that ID.
func (m *Message) MarkToolCallStarted(toolCallID string, at time.Time) bool {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok && c.ID == toolCallID {
			c.StartedAt = at.UnixMilli()
			m.Parts[i] = c
			return true
		}
	}
	return false
}

func (m *Message) SetToolCalls(tc []ToolCall) {
	// remove any existing tool call part it could have multiple
	parts := make([]ContentPart, 0)
	for _, part := range m.Parts {
		if _, ok := part.(ToolCall); ok {
			continue
		}
		parts = append(parts, part)
	}
	m.Parts = parts
	for _, toolCall := range tc {
		m.Parts = append(m.Parts, toolCall)
	}
}

func (m *Message) AddToolResult(tr ToolResult) {
	m.Parts = append(m.Parts, tr)
}

func (m *Message) SetToolResults(tr []ToolResult) {
	for _, toolResult := range tr {
		m.Parts = append(m.Parts, toolResult)
	}
}

// Clone returns a deep copy of the message with an independent Parts slice.
// This prevents race conditions when the message is modified concurrently.
// The append accumulation buffers are dropped: they must not be shared
// between two messages that may both append.
func (m *Message) Clone() Message {
	clone := *m
	clone.Parts = make([]ContentPart, len(m.Parts))
	copy(clone.Parts, m.Parts)
	clone.textAccum = nil
	clone.thinkingAccum = nil
	return clone
}

// ResetStreamedContent removes all parts that were added during streaming
// (text, reasoning, tool calls, finish) so the message is ready for a
// retry. Non-streamed parts (images, binary attachments, tool results,
// shell commands) are preserved.
func (m *Message) ResetStreamedContent() {
	kept := m.Parts[:0]
	for _, part := range m.Parts {
		switch part.(type) {
		case TextContent, ReasoningContent, ToolCall, Finish:
			// Drop streamed parts.
		default:
			kept = append(kept, part)
		}
	}
	m.Parts = kept
}

func (m *Message) AddFinish(reason FinishReason, message, details string) {
	// remove any existing finish part
	for i, part := range m.Parts {
		if _, ok := part.(Finish); ok {
			m.Parts = slices.Delete(m.Parts, i, i+1)
			break
		}
	}
	m.Parts = append(m.Parts, Finish{Reason: reason, Time: time.Now().Unix(), Message: message, Details: details})
}

func (m *Message) AddImageURL(url, detail string) {
	m.Parts = append(m.Parts, ImageURLContent{URL: url, Detail: detail})
}

func (m *Message) AddBinary(mimeType string, data []byte) {
	m.Parts = append(m.Parts, BinaryContent{MIMEType: mimeType, Data: data})
}

func PromptWithTextAttachments(prompt string, attachments []Attachment) string {
	var sb strings.Builder
	sb.WriteString(prompt)
	addedAttachments := false
	for _, content := range attachments {
		if !content.IsText() {
			continue
		}
		if !addedAttachments {
			sb.WriteString("\n<system_info>The files below have been attached by the user, consider them in your response</system_info>\n")
			addedAttachments = true
		}
		if content.FilePath != "" {
			fmt.Fprintf(&sb, "<file path='%s'>\n", content.FilePath)
		} else {
			sb.WriteString("<file>\n")
		}
		sb.WriteString("\n")
		sb.Write(content.Content)
		sb.WriteString("\n</file>\n")
	}
	return sb.String()
}

func (m *Message) ToAIMessage() []fantasy.Message {
	var messages []fantasy.Message
	switch m.Role {
	case User:
		var parts []fantasy.MessagePart
		text := strings.TrimSpace(m.Content().Text)
		var textAttachments []Attachment
		for _, content := range m.BinaryContent() {
			if !strings.HasPrefix(content.MIMEType, "text/") {
				continue
			}
			textAttachments = append(textAttachments, Attachment{
				FilePath: content.Path,
				MimeType: content.MIMEType,
				Content:  content.Data,
			})
		}
		text = PromptWithTextAttachments(text, textAttachments)
		if text != "" {
			parts = append(parts, fantasy.TextPart{Text: text})
		}
		for _, content := range m.BinaryContent() {
			// skip text attachements
			if strings.HasPrefix(content.MIMEType, "text/") {
				continue
			}
			parts = append(parts, fantasy.FilePart{
				Filename:  content.Path,
				Data:      content.Data,
				MediaType: content.MIMEType,
			})
		}
		messages = append(messages, fantasy.Message{
			Role:    fantasy.MessageRoleUser,
			Content: parts,
		})
	case Assistant:
		var parts []fantasy.MessagePart
		reasoning := m.ReasoningContent()
		if reasoning.Thinking != "" {
			parts = append(parts, reasoning.aiPart())
		}
		text := strings.TrimSpace(m.Content().Text)
		if text != "" {
			parts = append(parts, fantasy.TextPart{Text: text})
		}
		for _, call := range m.ToolCalls() {
			parts = append(parts, fantasy.ToolCallPart{
				ToolCallID:       call.ID,
				ToolName:         call.Name,
				Input:            call.Input,
				ProviderExecuted: call.ProviderExecuted,
			})
		}
		messages = append(messages, fantasy.Message{
			Role:    fantasy.MessageRoleAssistant,
			Content: parts,
		})
	case Tool:
		var parts []fantasy.MessagePart
		for _, result := range m.ToolResults() {
			parts = append(parts, fantasy.ToolResultPart{
				ToolCallID: result.ToolCallID,
				Output:     result.aiOutput(),
			})
		}
		messages = append(messages, fantasy.Message{
			Role:    fantasy.MessageRoleTool,
			Content: parts,
		})
	}
	return messages
}

// aiPart returns the reasoning as a model request part, carrying each
// provider's reasoning signature in its provider options.
func (r ReasoningContent) aiPart() fantasy.ReasoningPart {
	part := fantasy.ReasoningPart{Text: r.Thinking, ProviderOptions: fantasy.ProviderOptions{}}
	if r.Signature != "" {
		part.ProviderOptions[anthropic.Name] = &anthropic.ReasoningOptionMetadata{
			Signature: r.Signature,
		}
	}
	if r.ResponsesData != nil {
		part.ProviderOptions[openai.Name] = r.ResponsesData
	}
	if r.ThoughtSignature != "" {
		part.ProviderOptions[google.Name] = &google.ReasoningMetadata{
			Signature: r.ThoughtSignature,
			ToolID:    r.ToolID,
		}
	}
	return part
}

// aiOutput returns the tool result as model request output. Media that
// can't be decoded is replaced with a placeholder so a corrupted
// session still replays.
func (tr ToolResult) aiOutput() fantasy.ToolResultOutputContent {
	if tr.IsError {
		return fantasy.ToolResultOutputContentError{
			Error: errors.New(tr.Content),
		}
	}
	if tr.Data == "" {
		return fantasy.ToolResultOutputContentText{
			Text: tr.Content,
		}
	}
	if !stringext.IsValidBase64(tr.Data) {
		return fantasy.ToolResultOutputContentText{
			Text: mediaLoadFailedPlaceholder,
		}
	}
	return fantasy.ToolResultOutputContentMedia{
		Data:      tr.Data,
		MediaType: tr.MIMEType,
	}
}
