package api

import "time"

// Derived state event types.
const (
	EventSubagentsChanged       = "subagents.changed"
	EventBackgroundTasksChanged = "background_tasks.changed"
	EventReturnedSteersChanged  = "returned_steers.changed"
	EventJobsChanged            = "jobs.changed"
)

// Subagents are the child sessions a task call runs in here, with the
// messages queued for each.
type Subagents struct {
	Running       []string                  `json:"running"`
	PendingSteers map[string][]PendingSteer `json:"pending_steers,omitempty"`
}

// PendingSteer is a message queued for a running subagent.
type PendingSteer struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	From       string `json:"from"`
	Interrupt  bool   `json:"interrupt,omitempty"`
	QuestionID int64  `json:"question_id,omitempty"`
}

// BackgroundTasks are the background task calls running here.
type BackgroundTasks struct {
	Tasks []BackgroundTask `json:"tasks"`
}

// BackgroundTask is one running background task call.
type BackgroundTask struct {
	CallID          string    `json:"call_id"`
	ChildSessionID  string    `json:"child_session_id"`
	ParentSessionID string    `json:"parent_session_id"`
	Handle          string    `json:"handle"`
	Description     string    `json:"description"`
	AgentType       string    `json:"agent_type"`
	StartedAt       time.Time `json:"started_at"`
}

// ReturnedSteers are steers task calls ended without delivering, waiting
// for a client to take them back to a person.
type ReturnedSteers struct {
	Items []SteersReturned `json:"items"`
}

// Jobs are the background shell jobs of this process.
type Jobs struct {
	Jobs []Job `json:"jobs"`
}

// Job is one background shell job.
type Job struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	// AncestorSessionIDs are SessionID's ancestors, so a client can list
	// a session tree's jobs.
	AncestorSessionIDs []string  `json:"ancestor_session_ids,omitempty"`
	Origin             string    `json:"origin"`
	Command            string    `json:"command"`
	Description        string    `json:"description"`
	WorkingDir         string    `json:"working_dir"`
	StartedAt          time.Time `json:"started_at"`
	CompletedAt        time.Time `json:"completed_at,omitzero"`
	LastOutputAt       time.Time `json:"last_output_at,omitzero"`
	Done               bool      `json:"done"`
	ExitCode           int       `json:"exit_code"`
	EndReason          string    `json:"end_reason,omitempty"`
}

// LSPState is one language server's state with its diagnostics.
type LSPState struct {
	Name        string         `json:"name"`
	State       string         `json:"state"`
	Error       string         `json:"error,omitempty"`
	Diagnostics LSPDiagnostics `json:"diagnostics"`
	ConnectedAt time.Time      `json:"connected_at,omitzero"`
}

// LSPDiagnostics counts a server's diagnostics by severity.
type LSPDiagnostics struct {
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
	Info     int `json:"info"`
	Hints    int `json:"hints"`
}

// ReloadPreview is what a restart would do, for its confirmation.
type ReloadPreview struct {
	PreflightOK     bool                    `json:"preflight_ok"`
	PreflightError  string                  `json:"preflight_error,omitempty"`
	QueuedBySession map[string][]QueuedItem `json:"queued_by_session,omitempty"`
	JobsToKill      []Job                   `json:"jobs_to_kill,omitempty"`
}
