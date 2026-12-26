package api

import "encoding/json"

// Event types recorded from the services.
const (
	EventSessionCreated       = "session.created"
	EventSessionUpdated       = "session.updated"
	EventSessionDeleted       = "session.deleted"
	EventMessageCreated       = "message.created"
	EventMessageUpdated       = "message.updated"
	EventMessageAppend        = "message.append"
	EventMessageDeleted       = "message.deleted"
	EventPermissionRequested  = "permission.requested"
	EventPermissionReviewed   = "permission.reviewed"
	EventPermissionResolved   = "permission.resolved"
	EventSessionBusy          = "session.busy"
	EventSubagentCallChanged  = "subagent_call.changed"
	EventLeadQuestionChanged  = "lead_question.changed"
	EventSteersReturned       = "steers.returned"
	EventNotification         = "notification"
	EventMCPChanged           = "mcp.changed"
	EventLSPChanged           = "lsp.changed"
	EventSkillsChanged        = "skills.changed"
	EventBranchSummaryChanged = "branch_summary.changed"
	EventTurnFinished         = "turn.finished"
	EventQueueChanged         = "queue.changed"
	EventModesChanged         = "modes.changed"
)

// PermissionRequest is a prompt waiting for a human. Params is the tool's
// own parameters, decoded by ToolName.
type PermissionRequest struct {
	ID            string          `json:"id"`
	SessionID     string          `json:"session_id"`
	ToolCallID    string          `json:"tool_call_id"`
	ToolName      string          `json:"tool_name"`
	Description   string          `json:"description"`
	Action        string          `json:"action"`
	Params        json.RawMessage `json:"params,omitempty"`
	Path          string          `json:"path"`
	Input         string          `json:"input"`
	InputSegments []string        `json:"input_segments,omitempty"`
	BouncerNote   string          `json:"bouncer_note,omitempty"`
	Bouncer       json.RawMessage `json:"bouncer,omitempty"`
	Review        json.RawMessage `json:"review,omitempty"`
	// ConfirmRule names the confirm rule that raised the prompt: answer
	// it with allow_once or deny only.
	ConfirmRule string `json:"confirm_rule,omitempty"`
	// RootSessionID is the root of SessionID's tree, which holds the
	// prompt's slot, and Audience the clients it is addressed to.
	RootSessionID string   `json:"root_session_id,omitempty"`
	Audience      Audience `json:"audience,omitzero"`
	// CreatedAt is when the prompt was shown, Unix ms.
	CreatedAt int64 `json:"created_at,omitempty"`
}

// PermissionResolved reports how a prompt for a tool call ended.
type PermissionResolved struct {
	ToolCallID string `json:"tool_call_id"`
	// RequestID is the prompt that was answered, when a person answered
	// one, and Client who did: a contract client's ID, or "local" for
	// the serving window itself.
	RequestID string `json:"request_id,omitempty"`
	Client    string `json:"client,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Outcome is granted, denied, or deferred when a restart withdrew
	// the prompt to ask it again.
	Outcome string `json:"outcome"`
}

// Permission outcomes.
const (
	PermissionGranted  = "granted"
	PermissionDenied   = "denied"
	PermissionDeferred = "deferred"
)

// SessionBusy reports a run starting or ending in a session.
type SessionBusy struct {
	SessionID string `json:"session_id"`
	Busy      bool   `json:"busy"`
	// TurnID is the running turn, and Resumes the turn it resumes after
	// a restart.
	TurnID  string `json:"turn_id,omitempty"`
	Resumes string `json:"resumes,omitempty"`
	// RunningStepMessageID is the assistant message of the step in flight.
	RunningStepMessageID string `json:"running_step_message_id,omitempty"`
	// DeferredToolCallIDs are tool calls a restart deferred, waiting for
	// their resume to write results.
	DeferredToolCallIDs []string `json:"deferred_tool_call_ids,omitempty"`
}

// SubagentCallChanged reports a task call's row created or ended, or its
// lease released.
type SubagentCallChanged struct {
	CallID    string `json:"call_id"`
	SessionID string `json:"session_id"`
	ParentID  string `json:"parent_id"`
	State     string `json:"state"`
	// Background is true for a call running in the background, and
	// PendingSteers the messages queued for it while it runs.
	Background    bool           `json:"background,omitempty"`
	PendingSteers []PendingSteer `json:"pending_steers,omitempty"`
	// UpdatedAt is when this copy was published, Unix ms: of two copies
	// from different endpoints, the newer wins.
	UpdatedAt int64 `json:"updated_at"`
}

// Question is a question a lead asked its chief. Times are Unix ms.
type Question struct {
	QuestionID   int64  `json:"question_id"`
	LeadID       string `json:"lead_id"`
	ChiefID      string `json:"chief_id"`
	State        string `json:"state"`
	Body         string `json:"body,omitempty"`
	Proposal     string `json:"proposal,omitempty"`
	Answer       string `json:"answer,omitempty"`
	Dismissal    bool   `json:"dismissal,omitempty"`
	AnswerSentAt int64  `json:"answer_sent_at,omitempty"`
	CreatedAt    int64  `json:"created_at,omitempty"`
	ResolvedAt   int64  `json:"resolved_at,omitempty"`
	Handle       string `json:"handle,omitempty"`
	LeadTitle    string `json:"lead_title,omitempty"`
	// NotifiedAt is when the question reached the chief, and WakeHeldAt
	// when a wake of the chief was first held with it pending, for the
	// reason WakeHeldReason (budget, paused, draft or restart; the latest
	// hold's). A question held and not yet notified waits on the
	// user while the chief is idle.
	NotifiedAt     int64  `json:"notified_at,omitempty"`
	WakeHeldAt     int64  `json:"wake_held_at,omitempty"`
	WakeHeldReason string `json:"wake_held_reason,omitempty"`
	// UpdatedAt is when the question last changed, Unix ms. It grows with
	// every change, so of two copies from different endpoints the one with
	// the larger value is newer.
	UpdatedAt int64 `json:"updated_at"`
	// Chief is the chief's first action on the question, absent until it
	// takes one.
	Chief *ChiefVerdict `json:"chief,omitempty"`
}

// ChiefVerdict is the chief's first action on a question and its reason.
type ChiefVerdict struct {
	// Verdict is answered, proposed or dismissed.
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
}

// UsageSummary is cost from step usage over [From, To), Unix ms, by chief
// and by lead.
type UsageSummary struct {
	From   int64        `json:"from"`
	To     int64        `json:"to"`
	Chiefs []ChiefUsage `json:"chiefs"`
}

// ChiefUsage is one chief's cost: Cost is everything under it, OwnCost its
// own session and its subagents that aren't leads.
type ChiefUsage struct {
	ChiefSessionID string      `json:"chief_session_id"`
	Cost           float64     `json:"cost"`
	OwnCost        float64     `json:"own_cost"`
	Leads          []LeadUsage `json:"leads"`
}

// LeadUsage is one lead's cost, its subagents' included.
type LeadUsage struct {
	SessionID string  `json:"session_id"`
	Cost      float64 `json:"cost"`
	// Handle and Label name the lead, closed ones included, so a client
	// needn't list closed leads to show whose cost it is.
	Handle string `json:"handle,omitempty"`
	Label  string `json:"label,omitempty"`
}

// EventLeadChanged is the type of a Lead state event.
const EventLeadChanged = "lead.changed"

// Lead is one of a chief's leads as it stands. Times are Unix ms.
type Lead struct {
	SessionID      string `json:"session_id"`
	ChiefSessionID string `json:"chief_session_id"`
	Handle         string `json:"handle"`
	Title          string `json:"title"`
	// Label is what the chief named the lead when it started it.
	Label string `json:"label"`
	// DisplayState is working, error, done, waiting, interrupted, idle or
	// closed. Waiting is a lead whose latest call completed with its own
	// background jobs still running, which wake it when they end.
	DisplayState string `json:"display_state"`
	// WaitingOn, on a waiting lead, says which jobs it waits on, such as
	// "job: gh pr checks --watch".
	WaitingOn  string `json:"waiting_on,omitempty"`
	StateSince int64  `json:"state_since"`
	// Unseen is true when the lead's latest activity came after it was
	// last viewed: its work ending (its latest call, or on a closed lead
	// the call before its close; never a call the user stopped or the
	// work of a lead the user closed) or its latest question that reached
	// the user (not one the chief answered or dismissed itself). A close
	// is no activity, so a lead seen before it closed stays seen.
	Unseen bool `json:"unseen"`
	// LastActivityAt is the time of that latest activity, 0 when it has
	// none.
	LastActivityAt int64 `json:"last_activity_at"`
	// RunsElsewhere is true when another live process runs its call.
	RunsElsewhere   bool          `json:"runs_elsewhere"`
	CurrentActivity *LeadActivity `json:"current_activity,omitempty"`
	LastCallState   string        `json:"last_call_state,omitempty"`
	Cost            float64       `json:"cost"`
	CreatedAt       int64         `json:"created_at"`
	FinishedAt      int64         `json:"finished_at,omitempty"`
	ViewedAt        int64         `json:"viewed_at,omitempty"`
	ClosedAt        int64         `json:"closed_at,omitempty"`
	// ClosedBy is chief or user on a closed lead.
	ClosedBy string `json:"closed_by,omitempty"`
	// Questions are its open and proposed questions, oldest first.
	Questions []Question `json:"questions,omitempty"`
	// Result is what its latest call returned once it ended: its report,
	// or why it failed or stopped.
	Result string `json:"result,omitempty"`
	// Changes are what it changed, one per worktree it wrote to, leaving
	// out repos at or under the config's options.notes_roots.
	Changes []LeadChange `json:"changes,omitempty"`
	// Recorded are its changes in those notes repos, one per worktree.
	Recorded []LeadChange `json:"recorded,omitempty"`
	// Asked is what the user asked that led the chief to start it; absent
	// when that isn't known for sure, and on leads from before it.
	Asked *LeadAsked `json:"asked,omitempty"`
}

// LeadAsked is what the user asked that led the chief to start a lead.
type LeadAsked struct {
	// Kind is prompt (his prompt to the chief) or answer (his answer to a
	// chief ask), inherited or not.
	Kind string `json:"kind"`
	// Text is the prompt as typed or the answer, up to 500 characters,
	// with attachments named on a last line.
	Text string `json:"text"`
	// Question is the ask he answered.
	Question string `json:"question,omitempty"`
	// At is when the chief's run started, Unix ms.
	At int64 `json:"at"`
	// ChiefMessageID is the chief's message holding the prompt or answer.
	ChiefMessageID string `json:"chief_message_id,omitempty"`
	// Via, when set, is the handle of the lead it was inherited from: the
	// one lead whose report the chief acted on.
	Via string `json:"via,omitempty"`
}

// LeadArtifacts is what a lead touched across every run, open or closed.
type LeadArtifacts struct {
	Changes  []LeadChange `json:"changes,omitempty"`
	Recorded []LeadChange `json:"recorded,omitempty"`
	// Files can be short when the walk of the lead's messages is cut short.
	Files []TouchedFile `json:"files,omitempty"`
	// PRs are the pull requests the lead's reports name that no change in
	// Changes holds, first named first, each with the URL as named. Only the
	// 8 newest named are looked up; an older one, or one gh couldn't read,
	// has only its number and URL.
	PRs []PullRequest `json:"prs,omitempty"`
	// Partial marks a reply that may be missing some or all of what the lead
	// has: no change read slot freed in time, the read's deadline passed,
	// the walk of the lead's messages was cut short, git couldn't read part
	// of it, or gh couldn't look a PR up.
	Partial bool `json:"partial,omitempty"`
}

// TouchedFile is a file the lead or its specialists wrote or edited.
type TouchedFile struct {
	Path    string `json:"path"`     // absolute
	FirstAt int64  `json:"first_at"` // Unix ms
	LastAt  int64  `json:"last_at"`  // Unix ms
	Edits   int    `json:"edits"`
}

// LeadChange is what a lead changed in one worktree.
type LeadChange struct {
	Repo     string `json:"repo"`
	Worktree string `json:"worktree"`
	Branch   string `json:"branch"`
	// Base is the pull request's base, else the remote's default branch;
	// it, Ahead and Unpushed are absent when the repo has neither.
	Base            string `json:"base,omitempty"`
	Ahead           *int   `json:"ahead,omitempty"`
	Unpushed        *int   `json:"unpushed,omitempty"`
	Uncommitted     int    `json:"uncommitted"`
	OnDefaultBranch bool   `json:"on_default_branch"`
	// Files are the files the lead changed: the lines its Commits changed,
	// plus the uncommitted lines of files it wrote with the file tools.
	Files []ChangedFile `json:"files"`
	// Commits are the commits the git commands in the lead's and its
	// specialists' shells made in this worktree that HEAD or a local branch
	// still reaches, oldest first. On a branch other leads share, theirs
	// can fall between them.
	Commits []LeadCommit `json:"commits,omitempty"`
	// CommitsBase is the first parent of the oldest of Commits and
	// CommitsHead the newest. Both are absent when the oldest is a root
	// commit, when any of Commits is a merge, or unless the range between
	// them holds every one of Commits (it may also hold others' commits).
	CommitsBase string       `json:"commits_base,omitempty"`
	CommitsHead string       `json:"commits_head,omitempty"`
	PR          *PullRequest `json:"pr,omitempty"`
	// PRError says why gh couldn't tell whether the branch has a pull
	// request; PR is then absent though one may exist.
	PRError string `json:"pr_error,omitempty"`
}

// LeadCommit is one commit a lead made.
type LeadCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	// CommittedAt is the commit's committer time, Unix ms.
	CommittedAt int64 `json:"committed_at"`
	// Pushed is true once a remote-tracking branch reaches the commit.
	Pushed bool `json:"pushed"`
}

// ChangedFile is one file a lead changed, with the lines it changed.
type ChangedFile struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
}

// PullRequest is a change's pull request.
type PullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	// State is open, merged or closed.
	State string `json:"state"`
	Draft bool   `json:"draft"`
	Base  string `json:"base,omitempty"`
	// Checks is success, failure or pending, or empty with no checks.
	Checks string `json:"checks,omitempty"`
	// ReviewDecision is GitHub's review decision: approved,
	// changes_requested or review_required, or empty when the repo asks
	// for no review.
	ReviewDecision string `json:"review_decision,omitempty"`
}

// LeadActivity is what a working lead is doing: the tool it is on, and the
// description that call gave, such as a bash call's "Build GUI binary".
type LeadActivity struct {
	Tool        string `json:"tool"`
	Description string `json:"description,omitempty"`
}

// LeadMessageResult is lead.message's result.
type LeadMessageResult struct {
	// Delivered is steer or chief.
	Delivered string `json:"delivered"`
	TurnID    string `json:"turn_id,omitempty"`
}

// SteersReturned reports steers a task call ended without delivering.
type SteersReturned struct {
	ID            string   `json:"id,omitempty"`
	RootSessionID string   `json:"root_session_id"`
	SessionID     string   `json:"session_id"`
	Steers        []string `json:"steers"`
	Reason        string   `json:"reason"`
	// Client is the client that sent the steers, which alone takes them
	// back; "" for the serving window's own TUI.
	Client string `json:"client,omitempty"`
}

// Notification is a domain event worth telling the user about.
type Notification struct {
	SessionID    string `json:"session_id"`
	SessionTitle string `json:"session_title"`
	Type         string `json:"type"`
	ProviderID   string `json:"provider_id,omitempty"`
	Error        string `json:"error,omitempty"`
	Detail       string `json:"detail,omitempty"`
	WaitMillis   int64  `json:"wait_ms,omitempty"`
	// Audience is the clients it is addressed to, as a prompt's.
	Audience Audience `json:"audience,omitzero"`
}

// MCPChanged reports an MCP server's state or lists changing.
type MCPChanged struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
	Tools     int    `json:"tools"`
	Prompts   int    `json:"prompts"`
	Resources int    `json:"resources"`
}

// SkillState is a skill file's latest discovery status.
type SkillState struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// BranchSummaryChanged reports a branch summary run starting or ending.
type BranchSummaryChanged struct {
	SessionID string `json:"session_id"`
	RunID     string `json:"run_id"`
	Agent     string `json:"agent"`
	State     string `json:"state"`
	SummaryID string `json:"summary_id,omitempty"`
	Error     string `json:"error,omitempty"`
}

// TurnFinished reports the end of a turn, whoever started it.
type TurnFinished struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	// Outcome is done, failed, cancelled or restarting.
	Outcome string `json:"outcome"`
	Error   string `json:"error,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// QueuedInput is a prompt waiting in a session's queue, or handed back to
// edit.
type QueuedInput struct {
	Text        string       `json:"text"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Skills      []string     `json:"skills,omitempty"`
	EndsEdit    bool         `json:"ends_edit,omitempty"`
	// Forwarded marks a message the user sent a stopped lead, which goes
	// to the chief headed "About <handle>: ".
	Forwarded bool `json:"forwarded,omitempty"`
	// Untyped marks a prompt the user didn't type, such as one an agent or
	// Anvil wrote, which no lead its run starts says the user asked.
	Untyped bool `json:"untyped,omitempty"`
}

// QueuedItem is one entry of a session's queue.
type QueuedItem struct {
	ID    string      `json:"id"`
	Input QueuedInput `json:"input"`
}

// Attachment is a file sent with a prompt.
type Attachment struct {
	FilePath string `json:"file_path"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
	Content  []byte `json:"content"`
}

// Queue is a session's queue as it stands.
type Queue struct {
	SessionID string       `json:"session_id"`
	Paused    bool         `json:"paused"`
	Items     []QueuedItem `json:"items"`
}

// Modes are the instance-wide permission modes.
type Modes struct {
	Yolo              string `json:"yolo"`
	YoloLevel         int    `json:"yolo_level"`
	Bouncer           string `json:"bouncer"`
	BouncerConfigured bool   `json:"bouncer_configured"`
}

// Snapshot is the first event of a stream: the current state of each
// scope it subscribed to, consistent with Seq.
type Snapshot struct {
	Seq    string                   `json:"seq"`
	Scopes map[string]ScopeSnapshot `json:"scopes"`
}

// ScopeSnapshot holds one scope's state. Fields that don't belong to the
// scope are empty.
type ScopeSnapshot struct {
	Info              *Info              `json:"info,omitempty"`
	Modes             *Modes             `json:"modes,omitempty"`
	PendingPermission *PermissionRequest `json:"pending_permission,omitempty"`
	// PendingPermissions are every waiting prompt, oldest first, once
	// several can wait; PendingPermission stays the oldest.
	PendingPermissions []PermissionRequest `json:"pending_permissions,omitempty"`
	BusySessions       []string            `json:"busy_sessions,omitempty"`
	Session            *Session            `json:"session,omitempty"`
	Queue              *Queue              `json:"queue,omitempty"`
	BusyState          *SessionBusy        `json:"busy_state,omitempty"`
	// BusyStates are every working session's busy state, for session:*.
	BusyStates []SessionBusy `json:"busy_states,omitempty"`
	Leads      []Lead        `json:"leads,omitempty"`
	// Asks are the chief's own open questions to the user, which have no
	// lead to nest in; a question is an ask when its lead_id is its
	// chief_id.
	Asks            []Question            `json:"asks,omitempty"`
	Instance        *InstanceState        `json:"instance,omitempty"`
	SubagentCalls   []SubagentCallChanged `json:"subagent_calls,omitempty"`
	BackgroundTasks []BackgroundTask      `json:"background_tasks,omitempty"`
	ReturnedSteers  []ReturnedSteers      `json:"returned_steers,omitempty"`
	Jobs            []Job                 `json:"jobs,omitempty"`
	LSP             []LSPState            `json:"lsp,omitempty"`
	MCP             []MCPChanged          `json:"mcp,omitempty"`
	Skills          []SkillState          `json:"skills,omitempty"`
	Config          *Config               `json:"config,omitempty"`
	Commands        []Command             `json:"commands,omitempty"`
}

// TurnTicket is turn.submit's result.
type TurnTicket struct {
	TurnID string `json:"turn_id"`
	// Disposition is "started" or "queued".
	Disposition string `json:"disposition"`
}

// EventQueueItemDropped is the type of a QueueItemDropped event.
const EventQueueItemDropped = "queue.item_dropped"

// QueueItemDropped reports a queued prompt leaving its queue without
// running: removed, taken back to edit, delivered as a steer, cleared,
// cancelled or forgotten.
type QueueItemDropped struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	Reason    string `json:"reason"`
}

// EventInstanceChanged is the type of an InstanceState event.
const EventInstanceChanged = "instance.changed"

// InstanceState is the serving process's own state.
type InstanceState struct {
	ChiefSessionIDs []string    `json:"chief_session_ids,omitempty"`
	Ready           bool        `json:"ready"`
	Busy            bool        `json:"busy"`
	ForegroundBusy  bool        `json:"foreground_busy"`
	QueuedTotal     int         `json:"queued_total"`
	Model           *AgentModel `json:"model,omitempty"`
	DiagramsEnabled bool        `json:"diagrams_enabled"`
	// Draining is true while a restart drains the process.
	Draining bool   `json:"draining"`
	BuildID  string `json:"build_id"`
	// UpdateAvailable is a newer release to install, and UpdateReady a
	// newer installed binary waiting for the process to restart.
	UpdateAvailable *UpdateAvailable `json:"update_available,omitempty"`
	UpdateReady     *UpdateReady     `json:"update_ready,omitempty"`
	// UpdateFailed is an installed binary the host couldn't restart onto.
	UpdateFailed *UpdateFailed `json:"update_failed,omitempty"`
	// Links is options.links, where the GUI points compact references
	// such as repo#12 and Linear issue keys.
	Links *Links `json:"links,omitempty"`
}

// Links is the configured fallback for compact references: GitHub owners
// for a bare repo#12, in order, and the Linear workspace URL that the
// listed teams' issue keys link into.
type Links struct {
	GitHubOwners    []string `json:"github_owners,omitempty"`
	LinearWorkspace string   `json:"linear_workspace,omitempty"`
	LinearTeams     []string `json:"linear_teams,omitempty"`
}

// UpdateFailed is an installed binary whose restart failed: its build and
// why, such as its preflight failing.
type UpdateFailed struct {
	BuildID string `json:"build_id"`
	Reason  string `json:"reason"`
}

// UpdateAvailable is a newer Anvil release.
type UpdateAvailable struct {
	Version string `json:"version"`
}

// UpdateReady is an installed binary newer than the running one: its
// build and the shell jobs a restart onto it would kill. RestartAt, in
// Unix milliseconds, is the earliest the busy host restarts onto it by
// itself once no shell runs; absent while the host is idle.
type UpdateReady struct {
	BuildID   string `json:"build_id"`
	Jobs      []Job  `json:"jobs"`
	RestartAt int64  `json:"restart_at,omitempty"`
}

// EventTurnStarted is the type of a TurnStarted event.
const EventTurnStarted = "turn.started"

// TurnStarted reports a turn starting to run.
type TurnStarted struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	// Resumes is the turn this one resumes after a restart.
	Resumes string `json:"resumes,omitempty"`
}

// Turn outcomes.
const (
	OutcomeDone       = "done"
	OutcomeFailed     = "failed"
	OutcomeCancelled  = "cancelled"
	OutcomeRestarting = "restarting"
)

// ReviewResult is review.submit's result: where the review went.
type ReviewResult struct {
	// Delivered is steer (the running lead got it) or chief.
	Delivered string `json:"delivered"`
	// SessionID is the owning lead, or the chief with no owner.
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id,omitempty"`
}

// AgentModel is the large model: the selection in config and the model's
// catalogue entry, each as its own package encodes it.
type AgentModel struct {
	Selected SelectedModel `json:"selected"`
	Catwalk  Model         `json:"catwalk"`
}
