// Package workspace defines the Workspace interface used by all
// frontends (TUI, CLI) to interact with a running workspace. Two
// implementations exist: one wrapping a local app.App instance and one
// wrapping the HTTP client SDK.
package workspace

import (
	"context"
	"errors"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	mcptools "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/skills"
)

// ErrRestarting is what AgentRun returns when its turn stopped for a
// restart of the serving process, which resumes it: neither success nor
// failure.
var ErrRestarting = errors.New("anvil is restarting; the turn resumes after the restart")

// ErrRestartRefused is what AgentRun returns when a restart refused the
// prompt before admitting it: nothing carries it, so the caller keeps it
// and sends it again once Anvil is back.
var ErrRestartRefused = errors.New("anvil is restarting; send the prompt again once it's back")

type admittedKey struct{}

// WithAdmitted returns ctx carrying fn, which a remote workspace's AgentRun
// calls once the host admits the prompt, before the turn it starts ends. An
// in-process AgentRun never calls it.
func WithAdmitted(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, admittedKey{}, fn)
}

// NoteAdmitted calls the function WithAdmitted put on ctx, if any.
func NoteAdmitted(ctx context.Context) {
	if fn, ok := ctx.Value(admittedKey{}).(func()); ok {
		fn()
	}
}

// ReloadReport is the outcome of [Workspace.ReloadConfigAndPlugins].
type ReloadReport struct {
	// ConfigErr is set when config could not be re-read; the previous
	// config stays live.
	ConfigErr error
	// ApplyErr is set when the reloaded config was published but could not
	// be pushed into the running services.
	ApplyErr error
	// PluginsErr is set when plugin discovery failed; the previous plugin
	// agents stay live.
	PluginsErr     error
	PluginWarnings []agent.PluginWarning
	// PluginsSkipped is set when there is no agent coordinator yet
	// (onboarding).
	PluginsSkipped bool
	// PluginsBusy is set when a turn was running, so plugins were not
	// reloaded. Config was still applied.
	PluginsBusy bool
	// RestartRequired names the settings changed since startup that only
	// /reload-instance applies.
	RestartRequired []string
}

// LSPClientInfo holds information about an LSP client's state. This is
// the frontend-facing type; implementations translate from the
// underlying app or proto representation.
type LSPClientInfo struct {
	Name            string
	State           lsp.ServerState
	Error           error
	DiagnosticCount int
	ConnectedAt     time.Time
}

// LSPEventType represents the type of LSP event.
type LSPEventType string

const (
	LSPEventStateChanged       LSPEventType = "state_changed"
	LSPEventDiagnosticsChanged LSPEventType = "diagnostics_changed"
)

// CommandsChanged tells the TUI that the workspace's commands changed, so
// it reloads them.
type CommandsChanged struct{}

// InstanceChanged tells the TUI that config or instance state (such as
// the agent's model) changed somewhere other than its own Update, so it
// redraws what it shows of them.
type InstanceChanged struct{}

// LSPEvent represents an LSP event forwarded to the TUI.
type LSPEvent struct {
	Type            LSPEventType
	Name            string
	State           lsp.ServerState
	Error           error
	DiagnosticCount int
}

// AgentModel holds the model information exposed to the UI.
type AgentModel struct {
	CatwalkCfg catwalk.Model
	ModelCfg   config.SelectedModel
}

// Workspace is the main abstraction consumed by the TUI and CLI. It
// groups every operation a frontend needs to perform against a running
// workspace, regardless of whether the workspace is in-process or
// remote.
type Workspace interface {
	// Sessions
	CreateSession(ctx context.Context, title string) (session.Session, error)
	GetSession(ctx context.Context, sessionID string) (session.Session, error)
	ListSessions(ctx context.Context, workingDir string) ([]session.Session, error)
	SaveSession(ctx context.Context, sess session.Session) (session.Session, error)
	RenameSession(ctx context.Context, sessionID string, title string, titleIsCustom bool) error
	SetSessionPin(ctx context.Context, sessionID string, pinned bool, note string) error
	DeleteSession(ctx context.Context, sessionID string) error
	CreateAgentToolSessionID(messageID, toolCallID string) string
	ParseAgentToolSessionID(sessionID string) (messageID string, toolCallID string, ok bool)
	// ChiefSessionID returns the chief session when this process is the
	// chief window (anvil --chief), or "". A chief window holds only that
	// session.
	ChiefSessionID() string

	// Messages
	ListMessages(ctx context.Context, sessionID string) ([]message.Message, error)
	ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error)
	ListUserMessagesByWorkingDir(ctx context.Context, workingDir string) ([]message.Message, error)
	GetBranchPath(ctx context.Context, leafMessageID string) ([]message.Message, error)
	GetAllSessionMessages(ctx context.Context, sessionID string) ([]message.Message, error)
	MoveLeaf(ctx context.Context, sessionID, leafMessageID string) error
	// WriteMetadataEntry creates a metadata message under the session's
	// current leaf, whatever params.ParentMessageID says, and advances the
	// leaf to it.
	WriteMetadataEntry(ctx context.Context, sessionID string, params message.CreateMessageParams) error

	// Agent
	// AgentRun sends the rendered prompt, with input's attachments, and
	// keeps input so a queued prompt can be handed back to edit. An
	// attached workspace returns ErrRestarting when a restart stopped the
	// turn.
	AgentRun(ctx context.Context, sessionID, prompt string, input agent.QueuedInput) error
	AgentCancel(sessionID string)
	AgentIsBusy() bool
	AgentIsSessionBusy(sessionID string) bool
	// AgentDeferredToolCalls lists the tool calls of the session's last
	// turn that a restart deferred, which wait for its resume.
	AgentDeferredToolCalls(sessionID string) []string
	// AgentIsStepRunning reports whether the step that created the
	// assistant message is still in flight, so its result-less tool calls
	// are running rather than orphaned.
	AgentIsStepRunning(assistantMessageID string) bool
	AgentModel() AgentModel
	AgentIsReady() bool
	AgentQueuedPrompts(sessionID string) int
	AgentQueuedItems(sessionID string) []agent.QueuedItem
	AgentQueuedPromptsTotal() int
	AgentQueuedItemsBySession() map[string][]agent.QueuedItem
	AgentRemoveQueued(sessionID, itemID string) (agent.QueuedInput, error)
	AgentEditQueued(sessionID, itemID string) (agent.QueuedInput, error)
	AgentMoveQueued(sessionID, itemID string, delta int) error
	AgentSetQueuePaused(sessionID string, paused bool)
	AgentQueuePaused(sessionID string) bool
	AgentEndQueueEdit(sessionID string)
	AgentSetQueueDialogOpen(sessionID string, open bool)
	AgentClearQueue(sessionID string)
	// AgentSteerSubagent sends a human message to the subagent running in
	// childSessionID; with interrupt it also cuts off its current attempt.
	AgentSteerSubagent(childSessionID, text string, interrupt bool) error
	// AgentCancelSubagent cancels the task call running in childSessionID.
	AgentCancelSubagent(childSessionID string) bool
	// AgentSubagentRunning reports whether a task call is running in
	// childSessionID.
	AgentSubagentRunning(childSessionID string) bool
	// AgentCallRunning reports whether call, as its row was read, still
	// runs: in this process, which runs its child, or in another live one
	// that owns the row.
	AgentCallRunning(call session.SubagentCall) bool
	// AgentRunningBackgroundTasks lists the background task calls running
	// for parentSessionID, or for every session when it's "".
	AgentRunningBackgroundTasks(parentSessionID string) []agent.BackgroundTask
	// AgentBackgroundRequester names the running background task call
	// whose work goes on in sessionID, or "". It reads only memory, so the
	// TUI may call it from Update.
	AgentBackgroundRequester(sessionID string) string
	// AgentDrain readies this process for a restart as a host's drain does:
	// it stops admitting work, kills shell jobs, stops turns after their
	// step and carries the queue, for the process the reload execs to
	// resume. resume resumes them here instead, for a reload that gives up.
	AgentDrain(ctx context.Context) (resume func(), err error)
	// ReloadsHost reports whether /reload-instance restarts the instance
	// this workspace is attached to, through HostReload, rather than this
	// process reloading itself.
	ReloadsHost() bool
	// BackgroundTasksOutliveWindow reports whether background task calls
	// run on after this window quits: true when they run in a host, which
	// stays up while any runs.
	BackgroundTasksOutliveWindow() bool
	// HostReload asks the attached instance to restart in place on its new
	// binary, once the person confirmed it; it returns once the instance
	// has checked the binary and started its drain. An in-process
	// workspace fails with ErrReloadsItself.
	HostReload(ctx context.Context) error
	// GetSubagentCall returns the stored link of the task call callID. It
	// fails with sql.ErrNoRows for calls made before links were stored.
	GetSubagentCall(ctx context.Context, callID string) (session.SubagentCall, error)
	// AgentTakeReturnedSteers returns, and forgets, steers that task calls
	// working for rootSessionID ended without delivering.
	AgentTakeReturnedSteers(rootSessionID string) []agent.SubagentSteersReturned
	// AgentSubagentQueuedMessages lists, with their IDs, the messages
	// queued for childSessionID's subagent: the user's steers and the
	// chief's read-only follow-ups.
	AgentSubagentQueuedMessages(childSessionID string) []agent.PendingSteer
	// AgentRemoveSubagentSteer and AgentTakeBackSubagentSteer drop the
	// user's queued steer id, the second returning its text. Both fail
	// with agent.ErrSteerDelivered once the subagent has it.
	AgentRemoveSubagentSteer(childSessionID, id string) error
	AgentTakeBackSubagentSteer(childSessionID, id string) (string, error)
	// AnswerLeadQuestion sends text the user typed in a lead as the answer
	// to its question id, and returns the answer_sent_at it went with. Only
	// the chief window can.
	AnswerLeadQuestion(ctx context.Context, id int64, text string) (int64, error)
	// AgentIsForegroundBusy reports whether a run the user waits on is
	// active; in a chief window, running leads don't count.
	AgentIsForegroundBusy() bool
	// ChiefLeads returns the chief's unclosed leads with their state and
	// open and proposed questions.
	ChiefLeads(ctx context.Context, chiefSessionID string) ([]ChiefLead, error)
	// ChiefAsks returns the chief's open and proposed asks, its own
	// questions to the user, oldest first.
	ChiefAsks(ctx context.Context, chiefSessionID string) ([]session.LeadQuestion, error)
	// MarkLeadViewed records that the user viewed the lead in sessionID
	// now. Only the chief window calls it.
	MarkLeadViewed(ctx context.Context, sessionID string) error
	AgentSummarize(ctx context.Context, sessionID string) error
	// AgentStartBranchSummary starts summarizing the branch the user
	// rewound from, in the background, and returns the run's ID. Its
	// progress arrives as branchsummaries events. The session is reserved
	// before it returns, so messages sent afterwards queue behind it.
	AgentStartBranchSummary(req agent.BranchSummaryRequest) (string, error)
	// AgentCancelBranchSummary cancels the session's running summary.
	AgentCancelBranchSummary(sessionID string)
	// AgentBranchSummaryRunning reports whether the session has a summary
	// running.
	AgentBranchSummaryRunning(sessionID string) bool
	// AgentDiscardBranchSummary deletes an unused branch summary.
	AgentDiscardBranchSummary(ctx context.Context, sessionID, summaryID string) error
	// AgentBranchSummarizers lists the agents that can summarize branches,
	// the built-in first.
	AgentBranchSummarizers() []string
	// AgentCarryResults gives the session's current branch, after the
	// user moved to it, the background results its path started but
	// doesn't hold, as one notice under the leaf, and returns the new
	// leaf. On failure it returns the leaf as it is, if known.
	AgentCarryResults(ctx context.Context, sessionID string) (string, error)
	// AgentBranchWorthSummarizing reports whether rewinding from fromLeaf
	// to target leaves anything a summary could say.
	AgentBranchWorthSummarizing(ctx context.Context, fromLeaf, target string) (bool, error)
	AgentRegenerateTitle(ctx context.Context, sessionID string) error
	UpdateAgentModel(ctx context.Context) error
	InitOrchestratorAgent(ctx context.Context) error
	// SetComposerState reports whether a session is open in the TUI and
	// whether its composer has a draft or is navigating the branch tree,
	// so background job events only wake sessions the user isn't using.
	SetComposerState(sessionID string, open, hasDraft, navigating bool)
	GetDefaultSmallModel(providerID string) config.SelectedModel

	// Permissions
	PermissionGrant(perm permission.PermissionRequest)
	PermissionGrantSession(sessionID, toolPattern, inputPattern string, action config.PermissionAction) error
	PermissionGrantForever(toolPattern, inputPattern string, action config.PermissionAction, scope config.Scope) error
	PermissionDeny(perm permission.PermissionRequest, reason string)
	PermissionPending() (permission.PendingPermission, bool)
	PermissionYoloLevel() config.YoloLevel
	PermissionSetYoloLevel(level config.YoloLevel)
	PermissionBouncerConfigured() bool
	PermissionBouncerMode() permission.BouncerMode
	PermissionSetBouncerMode(mode permission.BouncerMode)
	PermissionUnresolvedCount(ctx context.Context, since time.Time) (int, error)
	PermissionLastTriage() time.Time

	// FileTracker
	FileTrackerRecordRead(ctx context.Context, sessionID, path string)
	FileTrackerLastReadTime(ctx context.Context, sessionID, path string) time.Time
	FileTrackerListReadFiles(ctx context.Context, sessionID string) ([]string, error)

	// LSP
	LSPStart(ctx context.Context, path string)
	LSPStopAll(ctx context.Context)
	LSPGetStates() map[string]LSPClientInfo
	LSPGetDiagnosticCounts(name string) lsp.DiagnosticCounts

	// Jobs

	// ListSessionJobs returns the jobs owned by sessionID or by any of its
	// descendant (subagent) sessions, in manager order.
	ListSessionJobs(sessionID string) []shell.JobInfo
	// RunningJobs returns the jobs still running, across all sessions.
	RunningJobs() []shell.JobInfo

	// Config (read-only data)
	Config() *config.Config
	// DiagramsEnabled reports options.tui.diagrams as it was at startup.
	DiagramsEnabled() bool
	WorkingDir() string
	Resolver() config.VariableResolver

	// Config mutations (proxied to server in client mode)
	UpdatePreferredModel(scope config.Scope, modelType config.SelectedModelType, model config.SelectedModel) error
	SetCompactMode(scope config.Scope, enabled bool) error
	SetTransparentBackground(scope config.Scope, enabled bool) error
	SetProviderAPIKey(scope config.Scope, providerID string, apiKey any) error
	SetConfigField(scope config.Scope, key string, value any) error
	RemoveConfigField(scope config.Scope, key string) error
	RefreshOAuthToken(ctx context.Context, scope config.Scope, providerID string) error
	// TestProviderAPIKey checks that apiKey reaches provider, from the host
	// that will use it.
	TestProviderAPIKey(provider catwalk.Provider, apiKey string) error

	// Project lifecycle
	InitializePrompt() (string, error)

	// Reload.

	// ReloadConfigAndPlugins re-reads config from disk, pushes it into the
	// services that copied it at startup, and re-scans plugins. Config and
	// plugins succeed or fail independently; the report says which.
	ReloadConfigAndPlugins(ctx context.Context) ReloadReport

	// Commands.

	// CustomCommands loads the user, project and plugin commands. It does
	// IO, so call it from a tea.Cmd.
	CustomCommands() ([]commands.CustomCommand, error)
	// MCPPromptCommands lists the connected MCP servers' prompts as
	// commands.
	MCPPromptCommands() []commands.MCPPrompt

	// Skills lists the skills in one read, which may be a call to the
	// server, so call it from a tea.Cmd.
	Skills() SkillCatalog
	// ActiveSkillByName returns the active skill with the given name, or nil
	// if not found.
	ActiveSkillByName(name string) *skills.Skill

	// MCP operations (server-side in client mode)
	MCPGetStates() map[string]mcptools.ClientInfo
	MCPRefreshPrompts(ctx context.Context, name string)
	MCPRefreshResources(ctx context.Context, name string)
	RefreshMCPTools(ctx context.Context, name string)
	// MCPRoutes returns how each MCP server's tools reach the model, in
	// name order, and false until MCP initialisation has finished.
	MCPRoutes() ([]agenttools.MCPRouteInfo, bool)
	// MCPResources lists the resources the connected MCP servers offer, in
	// server order.
	MCPResources() []MCPResource
	ReadMCPResource(ctx context.Context, name, uri string) ([]MCPResourceContents, error)
	GetMCPPrompt(clientID, promptID string, args map[string]string) (string, error)
	EnableDockerMCP(ctx context.Context) error
	DisableDockerMCP() error
	EnableMCP(ctx context.Context, name string) error
	DisableMCP(name string) error
	// MCPAuthenticate runs the OAuth authorization-code flow for the
	// named MCP server and, on success, reconnects it and rebuilds
	// the orchestrator's tool list. progress is called as the flow
	// advances and may be invoked from a non-UI goroutine; callers
	// must marshal it back onto the Bubble Tea loop themselves.
	MCPAuthenticate(
		ctx context.Context,
		name string,
		openURL func(string) error,
		progress func(mcpauth.Stage, string),
	) error

	// Events
	Subscribe(program *tea.Program)
	Shutdown()
}

// SkillCatalog is what the UI shows of the skills.
type SkillCatalog struct {
	// States are the discovered skills' states.
	States []*skills.SkillState
	// Builtin are the skills built into the workspace's binary, by name
	// and description.
	Builtin []*skills.Skill
	// Active are the active skills among States, with their instructions.
	Active []*skills.Skill
}

// MCPResource is a resource an MCP server offers.
type MCPResource struct {
	Server   string
	URI      string
	Name     string
	MIMEType string
}

// MCPResourceContents holds the contents of an MCP resource.
type MCPResourceContents struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mime_type,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     []byte `json:"blob,omitempty"`
}
