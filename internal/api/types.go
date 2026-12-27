package api

import "encoding/json"

// Session is a conversation or a child session.
type Session struct {
	ID               string  `json:"id"`
	ParentSessionID  string  `json:"parent_session_id,omitempty"`
	Title            string  `json:"title"`
	TitleIsCustom    bool    `json:"title_is_custom,omitempty"`
	MessageCount     int64   `json:"message_count"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	LeafMessageID    string  `json:"leaf_message_id,omitempty"`
	WorkingDir       string  `json:"working_dir"`
	EstimatedUsage   bool    `json:"estimated_usage,omitempty"`
	SummaryMessageID string  `json:"summary_message_id,omitempty"`
	Cost             float64 `json:"cost"`
	Todos            []Todo  `json:"todos,omitempty"`
	Pinned           bool    `json:"pinned,omitempty"`
	PinNote          string  `json:"pin_note,omitempty"`
	CreatedAt        int64   `json:"created_at"`
	UpdatedAt        int64   `json:"updated_at"`
}

// Todo is one item of a session's todo list.
type Todo struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"active_form"`
}

// Message is one node of a session's message tree. Parts is the list of
// content parts as [{"type": <tag>, "data": <part>}], the encoding the
// database stores; clients skip tags they don't know.
type Message struct {
	ID              string          `json:"id"`
	Role            string          `json:"role"`
	SessionID       string          `json:"session_id"`
	Parts           json.RawMessage `json:"parts"`
	Model           string          `json:"model,omitempty"`
	Provider        string          `json:"provider,omitempty"`
	ParentMessageID string          `json:"parent_message_id,omitempty"`
	MessageType     string          `json:"message_type"`
	CreatedAt       int64           `json:"created_at"`
	UpdatedAt       int64           `json:"updated_at"`
	// Trimmed reports that a window of a branch cut the message's bulky
	// tool parts (long outputs, data, large metadata, large inputs);
	// message.get returns it whole. A window also empties reasoning and
	// binary parts in place, which doesn't set Trimmed.
	Trimmed bool `json:"trimmed,omitempty"`
	// CallID is the run of its session the message belongs to, set in a
	// window of a branch whose session has runs.
	CallID string `json:"call_id,omitempty"`
}

// Messages is a list of messages consistent as of Seq. A window of a
// branch also says whether the branch holds messages before it, and lists
// the runs of its session (the task calls that ran in it), oldest first
// and empty rather than nil when it has none, the asks in it, and the
// task calls in it that ran a specialist.
type Messages struct {
	Messages   []Message  `json:"messages"`
	Seq        string     `json:"seq"`
	HasEarlier bool       `json:"has_earlier,omitempty"`
	Runs       []LeadRun  `json:"runs,omitzero"`
	Asks       []LeadAsk  `json:"asks,omitempty"`
	Tasks      []LeadTask `json:"tasks,omitempty"`
}

// LeadTask is a task call in a window that started or resumed a
// specialist: CallID is its run's ID (<message ID>$$<tool call ID>),
// SessionID the specialist's session, a resume's being the session it
// resumed, and State the run's state.
type LeadTask struct {
	ToolCallID string `json:"tool_call_id"`
	CallID     string `json:"call_id"`
	SessionID  string `json:"session_id"`
	State      string `json:"state"`
}

// LeadAsk is where the question an ask_chief call in a window asked
// stands: State is "open", "proposed", "answered" or "dismissed", Answer
// the answer or dismissal reason sent, and ByUser whether the user rather
// than the chief sent it.
type LeadAsk struct {
	ToolCallID string `json:"tool_call_id"`
	QuestionID int64  `json:"question_id"`
	State      string `json:"state"`
	Answer     string `json:"answer,omitempty"`
	ByUser     bool   `json:"by_user,omitempty"`
}

// LeadRun is one task call that ran in a session: Kind is "new" or
// "resume", and CreatedAt and FinishedAt are Unix seconds, FinishedAt 0
// while it runs. OpenerID is the message that opened the run: the
// branch's first user message for the first run, its resume injection for
// a later one, and none when the branch holds neither. OpenerText is that
// message's first 300 characters of text, Source and ByUser are the
// injection's (empty for the first run), and OpenedAt is the message's
// creation time in Unix seconds; a job wake's OpenerText is the first job
// notice its run holds, when it holds one. OpenedBy is who opened it:
// "brief" (the first run), "chief", "you" or "job".
type LeadRun struct {
	CallID     string  `json:"call_id"`
	Kind       string  `json:"kind"`
	State      string  `json:"state"`
	CreatedAt  int64   `json:"created_at"`
	FinishedAt int64   `json:"finished_at"`
	Cost       float64 `json:"cost"`
	OpenerID   string  `json:"opener_id,omitempty"`
	OpenerText string  `json:"opener_text,omitempty"`
	Source     string  `json:"source,omitempty"`
	ByUser     bool    `json:"by_user,omitempty"`
	OpenedAt   int64   `json:"opened_at,omitempty"`
	OpenedBy   string  `json:"opened_by"`
}

// ClientCount is the result of client.count: how many clients have an
// event stream open, the caller included.
type ClientCount struct {
	Clients int `json:"clients"`
}
