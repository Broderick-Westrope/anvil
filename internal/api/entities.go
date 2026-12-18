package api

import "time"

// Live state event types, one entity per key.
const (
	EventBackgroundTaskChanged = "background_task.changed"
	EventReturnedSteersChanged = "returned_steers.changed"
	EventJobChanged            = "job.changed"
)

// PendingSteer is a message queued for a running subagent.
type PendingSteer struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	From       string `json:"from"`
	Interrupt  bool   `json:"interrupt,omitempty"`
	QuestionID int64  `json:"question_id,omitempty"`
}

// BackgroundTask is one running background task call, key bg:<call_id>.
// Removed marks a call that has stopped running.
type BackgroundTask struct {
	CallID          string    `json:"call_id"`
	ChildSessionID  string    `json:"child_session_id,omitempty"`
	ParentSessionID string    `json:"parent_session_id,omitempty"`
	Handle          string    `json:"handle,omitempty"`
	Description     string    `json:"description,omitempty"`
	AgentType       string    `json:"agent_type,omitempty"`
	StartedAt       time.Time `json:"started_at,omitzero"`
	Removed         bool      `json:"removed,omitempty"`
}

// ReturnedSteers are the steers task calls working for a root session
// ended without delivering, key returned:<root_session_id>, waiting for
// the client that sent them to take them back. Empty once all are taken.
type ReturnedSteers struct {
	RootSessionID string           `json:"root_session_id"`
	Items         []SteersReturned `json:"items"`
}

// Job is one background shell job, key job:<id>. Removed marks a job the
// shell manager no longer holds.
type Job struct {
	Removed   bool   `json:"removed,omitempty"`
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

// ReloadPreview is what a restart would cost, for its confirmation: the
// queued prompts it carries and the jobs it would kill.
type ReloadPreview struct {
	QueuedBySession map[string][]QueuedItem `json:"queued_by_session,omitempty"`
	JobsToKill      []Job                   `json:"jobs_to_kill,omitempty"`
	// TurnsToStop are the sessions with a running turn, which a restart or
	// stop ends after its step and leaves to resume.
	TurnsToStop []string `json:"turns_to_stop,omitempty"`
}
