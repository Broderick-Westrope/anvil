package agent

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/cacheusage"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/agent/prompt"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	toolsmcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/filetracker"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/message"
	anthropicoauth "github.com/Broderick-Westrope/anvil/internal/oauth/anthropic"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/plugin"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/secrets"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"golang.org/x/sync/errgroup"

	"charm.land/fantasy/providers/openrouter"
)

//go:embed all:templates/agents
var agentMDFS embed.FS

// Coordinator errors.
var (
	errOrchestratorAgentNotConfigured  = errors.New("orchestrator agent not configured")
	errModelProviderNotConfigured      = errors.New("model provider not configured")
	errLargeModelNotSelected           = errors.New("large model not selected")
	errSmallModelNotSelected           = errors.New("small model not selected")
	errLargeModelProviderNotConfigured = errors.New("large model provider not configured")
	errSmallModelProviderNotConfigured = errors.New("small model provider not configured")
	errLargeModelNotFound              = errors.New("large model not found in provider config")
	errSmallModelNotFound              = errors.New("small model not found in provider config")
)

// ErrBusy is returned by Pause when active top-level runs don't finish
// within the budget.
var ErrBusy = errors.New("agent is busy")

// PluginWarning describes plugin content that a reload skipped because it
// could not be parsed. Warnings don't fail the reload.
type PluginWarning = plugin.Warning

// QueueObservable hears each change to a session's queue (its prompts,
// their order, its pause and holds), after QueuedItems and QueuePaused
// show it; a nil fn stops it.
type QueueObservable interface {
	SetQueueObserver(fn func(sessionID string))
}

// ClaimObservable hears each change to the sessions this process claims
// with runner claims, after ClaimedSessions shows it; a nil fn stops it.
type ClaimObservable interface {
	SetClaimObserver(fn func())
	// ClaimedSessions returns, sorted, the sessions this process claims.
	ClaimedSessions() []string
}

// TurnObservable hears each turn start, and each turn end or its queued
// item drop after the session's busy and queue changes for it; a nil fn
// stops it.
type TurnObservable interface {
	SetTurnObserver(fn func(TurnEvent))
}

// TurnSubmitter admits a user's prompt without waiting for its run.
type TurnSubmitter interface {
	SubmitInput(ctx context.Context, sessionID, prompt string, input QueuedInput) (TurnTicket, error)
}

type Coordinator interface {
	// INFO: (kujtim) this is not used yet we will use this when we have multiple agents
	// SetMainAgent(string)
	Run(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error)
	// RunInSession runs fn in sessionID's queue, in order with its turns:
	// it waits for work ahead of it and nothing else starts in the session
	// until it returns. It's for writes that must land on the session's
	// current branch, such as a metadata entry.
	RunInSession(ctx context.Context, sessionID string, fn func(ctx context.Context) error) error
	// Hold stops new runs from starting in sessionIDs and waits for their
	// in-flight runs to finish. Messages sent meanwhile queue; exclusive
	// work such as summarizing is refused. Holds nest. The idempotent
	// release lifts the hold and starts work queued behind it.
	Hold(ctx context.Context, sessionIDs []string) (release func(), err error)
	// ReserveSession stops new runs from starting in sessionID at once,
	// without waiting for runs in flight, until release. Messages sent
	// meanwhile queue.
	ReserveSession(sessionID string) (release func())
	// RunWake starts a turn for an idle session to deliver its pending
	// job events. See SessionAgent.RunWake.
	RunWake(ctx context.Context, sessionID string, eligible func() bool) (*fantasy.AgentResult, error)
	// CompactWhenIdle compacts the idle chief once it is due and returns
	// when to offer again. See coordinator.CompactWhenIdle.
	CompactWhenIdle(ctx context.Context, sessionID string, activeAt time.Time) (time.Time, error)
	// HoldWake records that a wake of sessionID was held before RunWake,
	// such as by a draft, so the chief's pending questions show as held.
	HoldWake(ctx context.Context, sessionID string)
	// WakeLead resumes a lead of this process's chief for a notice from
	// its own job, and reports whether sessionID is such a lead's.
	WakeLead(ctx context.Context, sessionID string) bool
	// CarryResults gives the session's current branch, after the user
	// moved to it, each finished background result its path started but
	// doesn't hold, as one notice under the leaf, and returns the new
	// leaf. On failure the leaf may still have moved, so it returns the
	// leaf as it is.
	CarryResults(ctx context.Context, sessionID string) (string, error)
	// DeliverableNotices says which of the session's pending background
	// notices its current branch may receive.
	DeliverableNotices(ctx context.Context, sessionID string) (jobevents.Deliverable, error)
	// WakeAllowed reports whether a wake of sessionID for deliverable
	// notices would get past RunWake's caps. See SessionAgent.WakeAllowed.
	WakeAllowed(sessionID string, deliverable jobevents.Deliverable) bool
	// SummarizeBranch summarizes the branch a user rewound from and stores
	// the summary under the rewind target. See BranchSummaryRequest.
	SummarizeBranch(ctx context.Context, req BranchSummaryRequest) (message.Message, error)
	// DiscardBranchSummary deletes an unused branch summary and moves the
	// leaf back to its parent.
	DiscardBranchSummary(ctx context.Context, sessionID, summaryID string) error
	// BranchSummarizers lists the agents that can summarize branches.
	BranchSummarizers() []string
	// BranchWorthSummarizing reports whether rewinding from fromLeaf to
	// target leaves anything a summary could say.
	BranchWorthSummarizing(ctx context.Context, fromLeaf, target string) (bool, error)
	IsSummarizing(sessionID string) bool
	Cancel(sessionID string)
	CancelAll()
	IsSessionBusy(sessionID string) bool
	// DeferredToolCalls lists the tool calls of sessionID's last turn that
	// a restart deferred, until the session's next turn starts.
	DeferredToolCalls(sessionID string) []string
	IsBusy() bool
	// IsForegroundBusy reports whether a run the user waits on is active:
	// in a chief process, the chief's own turn, so running leads don't
	// lock its model and effort controls or its herdr state; elsewhere,
	// IsBusy. Suspend, which stops the whole process, still needs IsBusy.
	IsForegroundBusy() bool
	// IsStepRunning reports whether the step that created the assistant
	// message is still in flight in this process, in any of the
	// coordinator's agents. A tool call without a result whose step isn't
	// running was orphaned, such as by a crash.
	IsStepRunning(assistantMessageID string) bool
	QueuedPrompts(sessionID string) int
	ClearQueue(sessionID string)
	// RunInput is Run for a prompt the user submitted, carrying the input
	// it was rendered from so a queued prompt can be handed back to edit.
	RunInput(ctx context.Context, sessionID, prompt string, input QueuedInput) (*fantasy.AgentResult, error)
	// QueuedItems lists the user's prompts queued on the session, in run
	// order.
	QueuedItems(sessionID string) []QueuedItem
	// QueuedItemsBySession lists the user's queued prompts of every
	// session that has any.
	QueuedItemsBySession() map[string][]QueuedItem
	// QueuedPromptsTotal counts the user's queued prompts in every session.
	QueuedPromptsTotal() int
	// RemoveQueued removes a queued prompt and returns its input; removing
	// the last one lifts the pause. It fails with ErrNotQueued once the
	// prompt has started or gone.
	RemoveQueued(sessionID, itemID string) (QueuedInput, error)
	// EditQueued is RemoveQueued for editing: it pauses the queue instead.
	EditQueued(sessionID, itemID string) (QueuedInput, error)
	// MoveQueued swaps a queued prompt with its neighbour delta (-1 or 1)
	// user prompts away.
	MoveQueued(sessionID, itemID string, delta int) error
	// SetQueuePaused pauses or resumes the session's queued prompts.
	SetQueuePaused(sessionID string, paused bool)
	QueuePaused(sessionID string) bool
	// EndQueueEdit reports that the composer no longer holds an edited
	// prompt, lifting a pause the edit or a failed turn set if nothing is
	// queued.
	EndQueueEdit(sessionID string)
	// SetQueueDialogOpen holds the session's queued prompts while the
	// queue dialog is open.
	SetQueueDialogOpen(sessionID string, open bool)
	// ForgetSession drops a deleted session's queued prompts and pause.
	ForgetSession(sessionID string)
	Summarize(context.Context, string) error
	RegenerateTitle(ctx context.Context, sessionID string) error
	// CompleteSmall sends one prompt to the small model, outside any
	// session, and returns its reply and the model's ID.
	CompleteSmall(ctx context.Context, system, prompt string) (text, model string, err error)
	Model() Model
	UpdateModels(ctx context.Context) error
	// ReloadPlugins re-discovers plugin content and rebuilds the
	// orchestrator. Skipped plugin content is returned as warnings.
	ReloadPlugins(ctx context.Context) ([]PluginWarning, error)
	// Pause stops new top-level runs from being admitted and waits for
	// active ones to finish, up to budget. On success the caller must
	// call resume. On timeout it un-pauses and returns ErrBusy.
	Pause(ctx context.Context, budget time.Duration) (resume func(), err error)
	SkillStates() []*skills.SkillState
	// ActiveSkillByName returns the active skill with the given name, or nil
	// if not found.
	ActiveSkillByName(name string) *skills.Skill
	// Drain readies the process for a restart: it stops admitting work,
	// asks every running turn to stop after its step, and cancels those
	// still mid-step after deadline. Each stopped turn writes a resume
	// marker, and queued prompts, handed-back steers and session grants
	// are carried for ResumeAfterRestart. A drain called while one runs,
	// or after one until ResumeAfterRestart, waits for it and returns its
	// error rather than draining again, after tightening it: a sooner
	// deadline, NoCompactionExtension and GrantsFirst take effect at once.
	Drain(ctx context.Context, deadline time.Duration, opts DrainOptions) error
	// ResumeAfterRestart lifts the drain, restores the grants, steers and
	// queued prompts this instance's drain carried, and resumes each turn
	// it stopped ahead of its session's prompts.
	ResumeAfterRestart(ctx context.Context) error
	// AbandonRestart drops what this instance's drain left for a restart:
	// resume markers and carried prompts, steers and grants, telling each
	// session whose turn or prompt it drops why. A host whose directory is
	// gone calls it, since no host will resume them.
	AbandonRestart(ctx context.Context, why string) error
	// ResumeStranded resumes the markers and restores the carried prompts
	// that dead instances left for this process, a host in dir: the chief
	// host takes the chief's, a plain host its directory's other
	// sessions'. Nothing of another directory's is touched.
	ResumeStranded(ctx context.Context, dir string) error
	// ResumeStrandedSession does what ResumeStranded does for one session,
	// under its runner claim, when this process first opens it or before a
	// prompt to it is admitted; it does nothing while another live process
	// holds the session.
	ResumeStrandedSession(ctx context.Context, sessionID string) error
	// RefreshMCPTools rebuilds the orchestrator's tool list after an MCP
	// server has been (re)connected. Without this, the orchestrator's
	// PrepareStep would still use a stale snapshot that omits the
	// server's tools.
	RefreshMCPTools(ctx context.Context, name string) error
	// MCPRoutes returns how each MCP server's tools reach the model, in
	// name order, and false until MCP initialisation has finished.
	MCPRoutes() ([]tools.MCPRouteInfo, bool)

	// SteerSubagent sends a human message to the subagent running in
	// childSessionID, delivered at its next step boundary. With interrupt,
	// it also cancels the subagent's current attempt and continues the
	// same task call with the message. It fails once the call has started
	// building its result, or when no call is running there.
	SteerSubagent(childSessionID, text string, interrupt bool) error
	// CancelSubagent ends the task call running in childSessionID, as
	// cancelled by a human. It reports false when none is running.
	CancelSubagent(childSessionID string) bool
	// SubagentRunning reports whether a task call is running in
	// childSessionID.
	SubagentRunning(childSessionID string) bool
	// CallOwnedElsewhere reports whether another live process owns a
	// background call row with this owner: instanceID, pid and start token.
	CallOwnedElsewhere(instanceID string, pid int, token int64) bool
	// AnswerLeadQuestion sends text, which the user typed in the lead, as
	// the answer to lead question id over the same path as the chief's
	// question_answer, then tells the chief at its next turn, and returns
	// the answer_sent_at it went with. Only the chief's process can.
	AnswerLeadQuestion(ctx context.Context, id int64, text string) (int64, error)
	// AdoptBackgroundCalls takes over the background task calls of Anvil
	// processes that died: a running call becomes interrupted and its
	// parent gets a notice saying how to resume it; a finished call whose
	// notice never reached its parent has it queued again.
	AdoptBackgroundCalls(ctx context.Context)
	// InterruptBackgroundTasks stops new background task calls, cancels
	// the running ones and waits, until ctx ends, for each to record
	// itself interrupted and queue its notice. Quit and reload call it;
	// reopen lets background calls start again when a reload is
	// abandoned.
	InterruptBackgroundTasks(ctx context.Context) (reopen func())
	// BackgroundRequester names the running background task call whose
	// work goes on in sessionID: its own child session or one below it.
	// It reads only memory, so the TUI may call it from Update; "" when
	// there is none.
	BackgroundRequester(sessionID string) string
	// RunningBackgroundTasks lists the background task calls running for
	// parentSessionID ("" for every session), oldest first.
	RunningBackgroundTasks(parentSessionID string) []BackgroundTask
	// SubagentQueuedMessages lists, with their IDs, the messages queued
	// for childSessionID's running task call and not yet taken for
	// delivery: the user's steers, and the chief's follow-ups, question
	// answers among them, which are read-only.
	SubagentQueuedMessages(childSessionID string) []PendingSteer
	// RemoveSubagentSteer drops the user's queued steer id. It fails with
	// ErrSteerDelivered once the subagent has it, and ErrSteerReadOnly
	// for a follow-up.
	RemoveSubagentSteer(childSessionID, id string) error
	// TakeBackSubagentSteer is RemoveSubagentSteer that returns the
	// steer's text.
	TakeBackSubagentSteer(childSessionID, id string) (string, error)
	// SubscribeSubagentEvents nudges subscribers when a task call ends
	// with steers it never delivered. The events can be dropped; the
	// steers wait in TakeReturnedSteers.
	SubscribeSubagentEvents(ctx context.Context) <-chan pubsub.Event[SubagentSteersReturned]
	// TakeReturnedSteers returns, and forgets, the steers task calls
	// working for rootSessionID ended without delivering.
	TakeReturnedSteers(rootSessionID string) []SubagentSteersReturned
	// SubscribeSubagentCalls, SubscribeLeadQuestions and
	// SubscribeSessionBusy report task call, lead question and run
	// changes. They're published must-deliver, but a subscriber far
	// behind can still miss one.
	SubscribeSubagentCalls(ctx context.Context) <-chan pubsub.Event[SubagentCallChanged]
	SubscribeLeadQuestions(ctx context.Context) <-chan pubsub.Event[LeadQuestionChanged]
	SubscribeSessionBusy(ctx context.Context) <-chan pubsub.Event[SessionBusyChanged]
}

type coordinator struct {
	admission       *admission
	askTurns        sync.Map
	hourCache       *hourCache
	now             func() time.Time
	compactHold     *csync.Map[string, time.Time]
	compactFailures *csync.Map[string, int]
	restarts        *restarts
	drains          drainOnce
	// carryFailed holds the sessions whose last carry at navigation, or
	// the backstop after it, failed, until a turn gets through: the results
	// it found are deliverable at the new leaf and would otherwise wake the
	// session before the user types. A sync.Map, unlike the csync maps,
	// works as a zero value, which the tests' bare coordinators rely on.
	carryFailed  sync.Map
	runningSteps *stepSet
	cfg          *config.ConfigStore
	sessions     session.Service
	messages     message.Service
	permissions  permission.Service
	filetracker  filetracker.Service
	lspManager   *lsp.Manager
	notify       pubsub.Publisher[notify.Notification]
	jobEvents    *jobevents.Store // Nil disables job notifications.
	jobArchive   tools.JobArchive // Nil disables persisted job fallbacks.
	onIdle       func(sessionID string)
	leadJobWakes leadJobWakes
	// jobWakeEnabled reports whether job events wake idle sessions; nil
	// means they never do.
	jobWakeEnabled func() bool
	// usageRecorder records per-response cache usage; nil disables it.
	usageRecorder *cacheusage.Recorder
	// secrets masks credentials in every model request; nil when masking
	// is off.
	secrets  *secrets.Detector
	herdrTab func(rootSessionID string) string
	dirCheck func() error

	// orchestrator is the eagerly-built top-level agent. Protected by orchestratorMu.
	// Do NOT use csync.Value[SessionAgent] — it panics on interface types backed by pointers.
	orchestrator SessionAgent
	// orchestratorMu guards the plugin-derived state below. Lock order:
	// agentBuildMu, then orchestratorMu. Never take agentBuildMu while
	// holding orchestratorMu; ReloadPlugins never takes agentBuildMu.
	orchestratorMu sync.RWMutex

	// agents is a lazy map of named sub-agents, populated on first delegation.
	agents *csync.Map[string, SessionAgent]

	// agentsGen counts plugin reloads so a sub-agent build that started
	// before one is not cached after it. Protected by orchestratorMu.
	agentsGen uint64

	// agentBuildMu serialises lazy agent construction to prevent duplicate
	// builds when two goroutines race on the same agent name. Lock order:
	// agentBuildMu, then orchestratorMu.
	agentBuildMu sync.Mutex

	// routesMu guards routes, the MCP route map. It stays nil until the
	// startup snapshot exists and is never written after.
	routesMu sync.Mutex
	routes   mcpRoutes

	// Admission gate for top-level runs (Run, RunWake, Summarize). While
	// pauses > 0 new runs wait on resumed; active counts admitted calls
	// from entry to return. Nested runs (sub-agents, auto-summarise, title
	// generation) go through SessionAgent directly and are never gated.
	admitMu sync.Mutex
	pauses  int
	active  int
	resumed chan struct{} // Closed and cleared when the last pause ends.

	// agentConfigs holds per-agent config loaded from cfg at init.
	agentConfigs map[string]config.Agent

	// agentMDs holds parsed agent .md description files, keyed by agent name.
	agentMDs map[string]prompt.AgentMD

	// Skills discovery results (session-start snapshot).
	allSkills    []*skills.Skill      // Pre-filter: all discovered after dedup.
	activeSkills []*skills.Skill      // Post-filter: active skills only.
	skillStates  []*skills.SkillState // Combined builtin + user states.
	skillTracker *skills.Tracker

	// plugins holds the discovered plugins so their skills paths can be
	// included in the View tool's auto-approval list. Protected by orchestratorMu.
	plugins []*plugin.Plugin
	// commands are the commands the chief starts leads on and leads follow
	// by path, loaded only in chief mode. Protected by orchestratorMu.
	commands []commands.CustomCommand

	// leases holds the child sessions task calls are running in.
	leases subagentLeases
	// background holds the running background task calls.
	background backgroundCalls
	// lifetime ends when Anvil does; background calls run under it.
	lifetime context.Context
	// own holds the questions this process asked and answered, which
	// recovery leaves alone.
	own ownQuestions
	// instanceID names this process on background rows; interactive
	// reports whether top-level sessions can be woken to receive their
	// results. Nil interactive means background calls are unavailable.
	instanceID  string
	interactive func() bool
	// endRowDelay is the wait between tries to record a background call's
	// end; 0 means defaultEndRowDelay.
	endRowDelay time.Duration
	// retryDelays are the waits before each automatic resume of a run
	// that failed transiently; nil means defaultRetryDelays.
	retryDelays []time.Duration
	// networkWaitDelays are the waits between probes while a provider is
	// unreachable; nil means defaultNetworkWaitDelays.
	networkWaitDelays []time.Duration
	// watched reports whether someone can see a network wait and stop
	// it; nil means nobody can, so runs don't wait (WithNetworkWait).
	watched func() bool
	// probeTimeout bounds one probe of one endpoint; 0 means
	// networkProbeTimeout.
	probeTimeout time.Duration
	// networkStuckAfter is how long a run waits for the network before the
	// user is told it may not be an outage; 0 means
	// defaultNetworkStuckAfter.
	networkStuckAfter time.Duration
	// probeNetwork checks a provider endpoint is reachable; nil means
	// dialProbe.
	probeNetwork       func(ctx context.Context, endpoint string) error
	subagentEventsOnce sync.Once
	subagentEvents     *pubsub.Broker[SubagentSteersReturned]
	// events publishes call, question and busy changes for the TUI.
	events agentEvents
	// returned holds steers handed back until the UI takes them.
	returnedMu sync.Mutex
	returned   []SubagentSteersReturned
	// unread holds, by child session, the follow-ups a task call ended
	// without delivering, for the subagent's next call to read.
	unreadMu sync.Mutex
	unread   map[string][]string
}

// CoordinatorOption configures a coordinator beyond its required
// dependencies.
type CoordinatorOption func(*coordinator)

// WithSecrets masks credentials in every model request with d, and guards
// tools against writing its placeholders. Without it, nothing is masked.
func WithSecrets(d *secrets.Detector) CoordinatorOption {
	return func(c *coordinator) { c.secrets = d }
}

// WithRunnerClaims claims each top-level session for this process with r
// while it has work here, and refuses work in a session another live
// process holds with a *WrongHostError. Without it, nothing is claimed.
func WithRunnerClaims(r *jobstore.SessionRunners) CoordinatorOption {
	return func(c *coordinator) { c.admission.runners = r }
}

// WithHerdrTab gives each shell the Herdr tab tab names for its root
// session, as HERDR_TAB_ID, when its process has no tab of its own; tab
// returns "" when no client views the session. Without it, shells get
// only the process's own tab.
func WithHerdrTab(tab func(rootSessionID string) string) CoordinatorOption {
	return func(c *coordinator) { c.herdrTab = tab }
}

// WithDirCheck refuses work, and file tools' new directories, while check
// fails, as a host does once its working directory is removed. Without
// it, nothing is checked.
func WithDirCheck(check func() error) CoordinatorOption {
	return func(c *coordinator) {
		c.dirCheck = check
		c.admission.dirCheck = check
	}
}

func NewCoordinator(
	ctx context.Context,
	cfg *config.ConfigStore,
	sessions session.Service,
	messages message.Service,
	permissions permission.Service,
	filetracker filetracker.Service,
	lspManager *lsp.Manager,
	notify pubsub.Publisher[notify.Notification],
	jobEvents *jobevents.Store,
	jobArchive tools.JobArchive,
	onIdle func(sessionID string),
	jobWakeEnabled func() bool,
	usageRecorder *cacheusage.Recorder,
	opts ...CoordinatorOption,
) (Coordinator, error) {
	// Discover plugins once for both skills and agents.
	plugins := plugin.DiscoverAll(cfg.Config().Plugins, nil)
	// Discover skills once at session start.
	allSkills, activeSkills, skillStates := discoverSkills(cfg, plugins)
	skillTracker := skills.NewTracker(activeSkills)

	c := &coordinator{
		lifetime:        ctx,
		admission:       newAdmission(ctx),
		runningSteps:    newStepSet(),
		hourCache:       &hourCache{},
		now:             time.Now,
		compactHold:     csync.NewMap[string, time.Time](),
		compactFailures: csync.NewMap[string, int](),
		cfg:             cfg,
		sessions:        sessions,
		messages:        messages,
		permissions:     permissions,
		filetracker:     filetracker,
		lspManager:      lspManager,
		notify:          notify,
		jobEvents:       jobEvents,
		jobArchive:      jobArchive,
		onIdle:          onIdle,
		jobWakeEnabled:  jobWakeEnabled,
		usageRecorder:   usageRecorder,
		allSkills:       allSkills,
		activeSkills:    activeSkills,
		skillStates:     skillStates,
		skillTracker:    skillTracker,
		plugins:         plugins,
		agents:          csync.NewMap[string, SessionAgent](),
	}
	for _, opt := range opts {
		opt(c)
	}
	c.admission.epoch = newEpoch()
	// Runs the admission queue starts on their own goroutines count as
	// active for Pause, but a cancelled submission stops waiting for one.
	c.admission.gate = c.admit
	c.admission.onUnwatchedError = c.reportUnwatchedError
	if c.chiefMode() {
		c.admission.onBusy = c.publishBusy
		c.admission.onTurn = c.askTurnEvent
	}
	context.AfterFunc(ctx, c.events.shutdown)

	// Enable MCP OAuth tool-name rename when the Anthropic provider uses
	// OAuth credentials. This must happen once during coordinator
	// initialisation, before any tools are registered.
	for providerCfg := range cfg.Config().Providers.Seq() {
		if providerCfg.ID == string(catwalk.InferenceProviderAnthropic) && providerCfg.OAuthToken != nil {
			toolsmcp.SetOAuthRename(true)
			break
		}
	}

	agentMDs, err := discoverAgentMDs(agentMDFS, plugins, nil)
	if err != nil {
		return nil, fmt.Errorf("loading agent descriptions: %w", err)
	}
	c.agentMDs = agentMDs

	if len(agentMDs) == 0 {
		slog.Warn("No specialist agents discovered; the orchestrator will handle all tasks directly. Configure plugins to provide agent definitions.")
	}

	// Validate delegates_to references. Warn on disabled refs, error on missing.
	agentMDSlice := make([]prompt.AgentMD, 0, len(agentMDs))
	for _, md := range agentMDs {
		agentMDSlice = append(agentMDSlice, md)
	}
	errs, warnings := prompt.ValidateDelegatesTo(agentMDSlice, cfg.Config().DisabledAgents)
	for _, w := range warnings {
		slog.Warn("Agent delegation warning", "error", w)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("agent delegates_to validation failed: %w", errors.Join(errs...))
	}

	// Convert AgentMD capability fields to config.Agent defaults and re-setup
	// the agent roster, replacing the hardcoded non-orchestrator defaults set
	// during config loading with values sourced from the .md frontmatter.
	// The store keeps them so later config reloads retain plugin agents.
	cfg.SetAgentDefaults(agentDefaultsFromMDs(agentMDs))
	c.agentConfigs = c.withLeadAgent(cfg.Config().Agents)
	c.commands = c.loadChiefCommands(plugins)

	// Build the orchestrator eagerly at the top-level depth.
	orchestratorCfg, ok := c.agentConfigs[config.AgentOrchestrator]
	if !ok {
		return nil, errOrchestratorAgentNotConfigured
	}
	// Pass waitForMCP=false: coordinator.Run already waits for MCP init and
	// rebuilds the tool list via UpdateModels before the first turn, so
	// blocking here at startup is redundant and adds significant latency.
	orchestrator, err := c.buildAgent(ctx, config.AgentOrchestrator, orchestratorCfg, c.rootDepth(), false)
	if err != nil {
		return nil, err
	}
	c.orchestratorMu.Lock()
	c.orchestrator = orchestrator
	c.orchestratorMu.Unlock()

	return c, nil
}

// agentDefaultsFromMDs converts every agent .md file into its config.Agent
// default.
func agentDefaultsFromMDs(agentMDs map[string]prompt.AgentMD) map[string]config.Agent {
	defaults := make(map[string]config.Agent, len(agentMDs))
	for name, md := range agentMDs {
		defaults[name] = agentConfigFromMD(name, md)
	}
	return defaults
}

// agentConfigFromMD converts the capability and model fields of a parsed
// agent .md file into a config.Agent default. Behavioural frontmatter (role,
// delegate_when, routing_hint) is consumed by the prompt builder instead.
func agentConfigFromMD(name string, md prompt.AgentMD) config.Agent {
	return config.Agent{
		ID:              name,
		Name:            agentIDToName(name),
		AllowedTools:    md.Tools,
		AllowedSkills:   md.Skills,
		AllowedMCP:      md.MCPs,
		Model:           md.Model,
		ReasoningEffort: md.ReasoningEffort,
		Think:           md.Think,
	}
}

// agentIDToName converts an agent ID (e.g. "devils-advocate") to a
// human-readable name (e.g. "Devils Advocate") by replacing hyphens with
// spaces and title-casing each word.
func agentIDToName(id string) string {
	words := strings.Fields(strings.ReplaceAll(id, "-", " "))
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

// loadAgentMDsFromDir reads *.md files from a filesystem directory (non-
// recursive, unlike loadAgentMDs which uses fs.WalkDir) and parses each one
// using prompt.ParseAgentMD. Used for plugin agent discovery. Subdirectories
// are intentionally ignored; plugin agents must be at the top level. Files
// that can't be read or parsed are skipped and reported to warn, which may
// be nil.
func loadAgentMDsFromDir(dir string, warn func(PluginWarning)) (map[string]prompt.AgentMD, error) {
	result := make(map[string]prompt.AgentMD)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading agent directory %q: %w", dir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".md")
		path := filepath.Join(dir, entry.Name())
		content, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("Failed to read plugin agent file", "path", path, "error", err)
			if warn != nil {
				warn(PluginWarning{Path: path, Err: fmt.Errorf("reading agent file: %w", err)})
			}
			continue
		}
		md, err := prompt.ParseAgentMD(name, content)
		if err != nil {
			slog.Warn("Failed to parse plugin agent file", "path", path, "error", err)
			if warn != nil {
				warn(PluginWarning{Path: path, Err: fmt.Errorf("parsing agent file: %w", err)})
			}
			continue
		}
		result[name] = md
	}
	return result, nil
}

// loadAgentMDs reads all *.md files from the given filesystem and parses
// each one using prompt.ParseAgentMD. The returned map is keyed by agent
// name (filename without extension).
func loadAgentMDs(fsys fs.FS) (map[string]prompt.AgentMD, error) {
	result := make(map[string]prompt.AgentMD)
	err := fs.WalkDir(fsys, "templates/agents", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		content, readErr := fs.ReadFile(fsys, path)
		if readErr != nil {
			return fmt.Errorf("reading %s: %w", path, readErr)
		}
		// Derive agent name from filename (strip directory and .md suffix).
		base := pathpkg.Base(path)
		name := strings.TrimSuffix(base, ".md")
		md, parseErr := prompt.ParseAgentMD(name, content)
		if parseErr != nil {
			return fmt.Errorf("parsing %s: %w", path, parseErr)
		}
		result[name] = md
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// discoverAgentMDs loads built-in agent definitions from the embedded
// filesystem and overlays plugin-provided definitions in reverse priority
// order (earlier-configured plugins win on name collisions). Plugin agent
// files that can't be loaded are skipped and reported to warn, which may be
// nil.
func discoverAgentMDs(builtinFS fs.FS, plugins []*plugin.Plugin, warn func(PluginWarning)) (map[string]prompt.AgentMD, error) {
	agentMDs, err := loadAgentMDs(builtinFS)
	if err != nil {
		return nil, err
	}
	for i := len(plugins) - 1; i >= 0; i-- {
		p := plugins[i]
		if p.AgentsPath == "" {
			continue
		}
		pluginAgentMDs, loadErr := loadAgentMDsFromDir(p.AgentsPath, warn)
		if loadErr != nil {
			slog.Warn("Failed to load plugin agents",
				"plugin", p.Name, "path", p.AgentsPath, "error", loadErr)
			if warn != nil {
				warn(PluginWarning{Path: p.AgentsPath, Err: loadErr})
			}
			continue
		}
		for name, md := range pluginAgentMDs {
			if existing, ok := agentMDs[name]; ok {
				existingSource := existing.Source
				if existingSource == "" {
					existingSource = "builtin"
				}
				slog.Warn("Plugin agent overrides existing agent",
					"plugin", p.Name, "agent", name,
					"existingSource", existingSource)
			}
			md.Source = "plugin:" + p.Name
			agentMDs[name] = md
		}
	}
	return agentMDs, nil
}

// admit waits until no Pause is in effect, then counts the caller as an
// active top-level run until it calls release. It returns ctx.Err() if ctx
// is done first.
func (c *coordinator) admit(ctx context.Context) (release func(), err error) {
	c.admitMu.Lock()
	for c.pauses > 0 {
		resumed := c.resumed
		c.admitMu.Unlock()
		select {
		case <-resumed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		c.admitMu.Lock()
	}
	c.active++
	c.admitMu.Unlock()
	return func() {
		c.admitMu.Lock()
		c.active--
		c.admitMu.Unlock()
	}, nil
}

// reportUnwatchedError tells the UI that a run admission started itself,
// with nobody waiting on its result, failed.
func (c *coordinator) reportUnwatchedError(sessionID string, err error) {
	slog.Warn("Queued run failed", "session", sessionID, "error", err)
	c.publishRunFailed(context.Background(), sessionID, err)
}

// publishRunFailed tells the UI that a run in sessionID failed with err
// and is waiting for the user.
func (c *coordinator) publishRunFailed(ctx context.Context, sessionID string, err error) {
	c.publishSure(ctx, notify.Notification{
		SessionID: sessionID, SessionTitle: c.sessionTitle(ctx, sessionID), Type: notify.TypeRunFailed, Error: err.Error(),
	})
}

// Pause stops new top-level runs from being admitted and waits for active
// ones to finish, up to budget. On success the caller must call resume. On
// timeout it un-pauses and returns ErrBusy. Overlapping pauses nest: runs
// are admitted again once every one has resumed.
func (c *coordinator) Pause(ctx context.Context, budget time.Duration) (resume func(), err error) {
	c.admitMu.Lock()
	if c.pauses == 0 {
		c.resumed = make(chan struct{})
	}
	c.pauses++
	c.admitMu.Unlock()

	var once sync.Once
	resume = func() {
		once.Do(func() {
			c.admitMu.Lock()
			defer c.admitMu.Unlock()
			c.pauses--
			if c.pauses == 0 {
				close(c.resumed)
				c.resumed = nil
			}
		})
	}

	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		c.admitMu.Lock()
		idle := c.active == 0
		c.admitMu.Unlock()
		if idle {
			return resume, nil
		}
		select {
		case <-ctx.Done():
			resume()
			return nil, ctx.Err()
		case <-deadline.C:
			resume()
			return nil, ErrBusy
		case <-poll.C:
		}
	}
}

// Run implements Coordinator.
func (c *coordinator) Run(ctx context.Context, sessionID string, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error) {
	return c.RunInput(ctx, sessionID, prompt, QueuedInput{Text: prompt, Attachments: attachments})
}

// RunInput implements Coordinator.
func (c *coordinator) RunInput(ctx context.Context, sessionID, prompt string, input QueuedInput) (*fantasy.AgentResult, error) {
	if err := c.checkInput(ctx, sessionID, prompt, input); err != nil {
		return nil, err
	}
	c.resumeStrandedBefore(ctx, sessionID)
	release, err := c.admit(ctx)
	if err != nil {
		return nil, c.refuseInput(sessionID, input, err)
	}
	defer release()
	job, err := c.inputSubmission(sessionID, prompt, input)
	if err != nil {
		return nil, err
	}
	return c.admission.submit(ctx, sessionID, job)
}

// SubmitInput implements TurnSubmitter: it admits the prompt as RunInput
// does and returns once it has queued or started. A started run goes on
// under ctx on its own goroutine, counting as active for Pause once it
// gets past a pause in progress, and its failure is reported as other
// unwatched runs' are.
func (c *coordinator) SubmitInput(ctx context.Context, sessionID, prompt string, input QueuedInput) (TurnTicket, error) {
	c.resumeStrandedBefore(ctx, sessionID)
	return c.submitInput(ctx, sessionID, prompt, input, false)
}

// submitInput is SubmitInput, but with paused it queues the prompt behind
// a paused queue even on an idle session.
func (c *coordinator) submitInput(ctx context.Context, sessionID, prompt string, input QueuedInput, paused bool) (TurnTicket, error) {
	if err := c.checkInput(ctx, sessionID, prompt, input); err != nil {
		return TurnTicket{}, err
	}
	job, err := c.inputSubmission(sessionID, prompt, input)
	if err != nil {
		return TurnTicket{}, err
	}
	job.paused = paused
	return c.admission.submitDetached(ctx, sessionID, job)
}

// SetTurnObserver implements TurnObservable.
func (c *coordinator) SetTurnObserver(fn func(TurnEvent)) {
	if !c.chiefMode() {
		c.admission.setTurnObserver(fn)
		return
	}
	c.admission.setTurnObserver(func(ev TurnEvent) {
		c.askTurnEvent(ev)
		if fn != nil {
			fn(ev)
		}
	})
}

// refuseInput ends the edit of a send refused before admission saw it,
// and returns err.
func (c *coordinator) refuseInput(sessionID string, input QueuedInput, err error) error {
	if input.EndsEdit && sessionID != "" {
		c.admission.endEdit(sessionID)
	}
	return err
}

// checkInput refuses a user's send that can't run in sessionID.
func (c *coordinator) checkInput(ctx context.Context, sessionID, prompt string, input QueuedInput) error {
	if sessionID == "" {
		return ErrSessionMissing
	}
	if err := c.refuseRun(ctx, sessionID); err != nil {
		return c.refuseInput(sessionID, input, err)
	}
	if prompt == "" && !message.ContainsTextAttachment(input.Attachments) {
		return c.refuseInput(sessionID, input, ErrEmptyPrompt)
	}
	return nil
}

// inputSubmission builds the submission that runs the user's prompt in
// sessionID.
func (c *coordinator) inputSubmission(sessionID, prompt string, input QueuedInput) (submission, error) {
	agentCfg, ok := c.orchestratorConfig()
	if !ok {
		return submission{}, c.refuseInput(sessionID, input, errOrchestratorAgentNotConfigured)
	}
	largeSelection, selectionErr := config.ResolveAgentModel(agentCfg, c.cfg.Config())
	smallSelection := c.cfg.Config().Models[config.SelectedModelTypeSmall]
	attachments := slices.Clone(input.Attachments)
	state := &runState{}
	// A client may send the prompt alone, with no input; one with skills
	// or attachments but no text had nothing typed.
	typedKnown := input.Text != "" || len(input.Attachments) > 0 || len(input.Skills) > 0
	asked := &askedRun{answer: input.answers, typed: input.Text, typedKnown: typedKnown, untyped: input.Untyped, forwarded: input.Forwarded}
	input.Attachments = attachments
	return submission{prompt: prompt, input: input, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
		// The turn's first step carries what a failed carry missed. The
		// failure stays recorded until a turn gets through, so one that fails
		// before its first step leaves the next to try.
		_, carryFailed := c.carryFailed.Load(sessionID)
		state.carryMissed = carryFailed
		if selectionErr != nil {
			return nil, selectionErr
		}
		ctx = context.WithValue(ctx, modelSelectionKey{}, modelSelection{large: largeSelection, small: smallSelection})
		result, err := c.runOwned(ctx, SessionAgentCall{SessionID: sessionID, Prompt: prompt, Attachments: attachments, state: state, asked: asked})
		switch {
		case state.backstopFailed:
			// A retry's backstop can fail too, losing the notice its first
			// attempt left; the next turn looks again.
			c.carryFailed.Store(sessionID, struct{}{})
		case carryFailed && err == nil:
			c.carryFailed.Delete(sessionID)
		}
		c.reportFailure(ctx, sessionID, err)
		return result, err
	}}, nil
}

func (c *coordinator) runOwned(ctx context.Context, first SessionAgentCall) (*fantasy.AgentResult, error) {
	sessionID, attachments := first.SessionID, first.Attachments
	// Wait for MCP initialization to complete before building the tool list.
	// Without this, slow-to-start MCP servers (e.g. stdio Python via uv) may
	// not have registered their tools yet when buildTools reads the registry,
	// so their tools silently never appear in the LLM tool palette — even
	// though anvil_info reports them as connected.
	if err := toolsmcp.WaitForInit(ctx); err != nil {
		return nil, fmt.Errorf("failed to wait for MCP initialization: %w", err)
	}

	// refresh models before each run
	if err := c.UpdateModels(ctx); err != nil {
		return nil, fmt.Errorf("failed to update models: %w", err)
	}

	orch := c.getOrchestrator()
	model := orch.Model()
	maxTokens := model.outputLimit()

	if !model.CatwalkCfg.SupportsImages && attachments != nil {
		// filter out image attachments
		filteredAttachments := make([]message.Attachment, 0, len(attachments))
		for _, att := range attachments {
			if att.IsText() {
				filteredAttachments = append(filteredAttachments, att)
			}
		}
		attachments = filteredAttachments
	}

	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return nil, errModelProviderNotConfigured
	}

	mergedOptions, temp, topP, topK, freqPenalty, presPenalty := mergeCallOptions(model, providerCfg)

	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		// NOTE(@andreynering): We don't return here because the event handling to ask the user to reauthenticate
		// depends on the flow below. If refresh fails, proceed with the token we have.
		slog.Error("Failed to refresh OAuth2 token. Proceeding with existing token.", "error", err)
	}

	base := SessionAgentCall{
		retrySummary: func(ctx context.Context, rejected string, err error) error {
			if !c.isUnauthorized(err) {
				return err
			}
			return c.retryAfterUnauthorized(ctx, providerCfg, rejected)
		},
		SessionID:        sessionID,
		MaxOutputTokens:  maxTokens,
		ProviderOptions:  mergedOptions,
		Temperature:      temp,
		TopP:             topP,
		TopK:             callTopK(providerCfg, topK),
		FrequencyPenalty: freqPenalty,
		PresencePenalty:  presPenalty,
		OnAuthRefresh:    c.makeAuthRefreshCallback(providerCfg),
	}
	endpoint := c.probeEndpoint(providerCfg)
	base.resume = c.resumer(orch, base, endpoint)
	run := func(next SessionAgentCall) (*fantasy.AgentResult, error) {
		return orch.Run(ctx, withNext(base, next))
	}
	// Snapshot skill state under lock to avoid a data race with
	// ReloadPlugins which writes these fields under orchestratorMu.
	c.orchestratorMu.RLock()
	activeSkillsSnap := slices.Clone(c.activeSkills)
	skillTrackerSnap := c.skillTracker
	c.orchestratorMu.RUnlock()

	first.Attachments = attachments
	beforeLoaded := skillTrackerSnap.LoadedNames()
	result, originalErr := run(first)
	logTurnSkillUsage(sessionID, first.Prompt, activeSkillsSnap, skillTrackerSnap, beforeLoaded)

	if c.isUnauthorized(originalErr) && !first.state.summaryFailed {
		if err := c.retryAfterUnauthorized(ctx, providerCfg, first.state.sentAuthToken); err == nil {
			// The refreshed run resumes after a transient failure too.
			result, originalErr = run(first)
		}
	}

	return c.resumeAfterTransientFailures(ctx, first, result, originalErr, run, c.networkWaiter(sessionID, endpoint, nil))
}

// CarryResults implements Coordinator. The leaf has already moved, so
// after any failure the results the carry would have found are deliverable
// there; the failure is recorded, while the session is still held, so no
// wake delivers them before the user types and the next turn carries them.
func (c *coordinator) CarryResults(ctx context.Context, sessionID string) (string, error) {
	release, err := c.Hold(ctx, []string{sessionID})
	if err != nil {
		c.carryFailed.Store(sessionID, struct{}{})
		return "", err
	}
	defer release()
	leaf, err := c.carryUnderHold(ctx, sessionID)
	if err != nil {
		c.carryFailed.Store(sessionID, struct{}{})
	} else {
		c.carryFailed.Delete(sessionID)
	}
	return leaf, err
}

// carryUnderHold runs CarryResults' carry while the session is held.
func (c *coordinator) carryUnderHold(ctx context.Context, sessionID string) (string, error) {
	sess, err := c.sessions.Get(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("get session %s: %w", sessionID, err)
	}
	if sess.LeafMessageID == "" {
		return "", nil
	}
	// Queue results held from before a restart now rather than at the
	// next adoption tick, so they're carried here instead of arriving
	// after the user's next message.
	c.AdoptBackgroundCalls(ctx)
	path, err := c.messages.GetBranchPath(ctx, sess.LeafMessageID)
	if err != nil {
		return sess.LeafMessageID, fmt.Errorf("get branch path to %s: %w", sess.LeafMessageID, err)
	}
	leaf, _, err := c.noticeRouter().carry(ctx, sessionID, sess.LeafMessageID, path, true)
	if leaf != sess.LeafMessageID {
		c.refreshSession(sessionID)
	}
	return leaf, err
}

// DeliverableNotices implements Coordinator.
func (c *coordinator) DeliverableNotices(ctx context.Context, sessionID string) (jobevents.Deliverable, error) {
	return c.noticeRouter().deliverableAt(ctx, sessionID)
}

func (c *coordinator) WakeAllowed(sessionID string, deliverable jobevents.Deliverable) bool {
	if _, failed := c.carryFailed.Load(sessionID); failed {
		return false
	}
	return c.getOrchestrator().WakeAllowed(sessionID, deliverable)
}

// RunWake implements Coordinator.
func (c *coordinator) RunWake(ctx context.Context, sessionID string, eligible func() bool) (*fantasy.AgentResult, error) {
	if _, failed := c.carryFailed.Load(sessionID); failed {
		return nil, ErrWakeNotAllowed
	}
	if err := c.refuseRun(ctx, sessionID); err != nil {
		return nil, err
	}
	release, err := c.admit(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// Cheap pre-check; the session agent re-checks under its dispatch
	// lock.
	if c.admission.busyWithWork(sessionID) {
		return nil, ErrSessionBusy
	}
	if err := toolsmcp.WaitForInit(ctx); err != nil {
		return nil, fmt.Errorf("failed to wait for MCP initialization: %w", err)
	}
	if err := c.UpdateModels(ctx); err != nil {
		return nil, fmt.Errorf("failed to update models: %w", err)
	}

	orch := c.getOrchestrator()
	model := orch.Model()
	maxTokens := model.outputLimit()
	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return nil, errModelProviderNotConfigured
	}
	mergedOptions, temp, topP, topK, freqPenalty, presPenalty := mergeCallOptions(model, providerCfg)
	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		slog.Error("Failed to refresh OAuth2 token before wake. Proceeding with existing token.", "error", err)
	}

	call := SessionAgentCall{
		SessionID:        sessionID,
		MaxOutputTokens:  maxTokens,
		ProviderOptions:  mergedOptions,
		Temperature:      temp,
		TopP:             topP,
		TopK:             callTopK(providerCfg, topK),
		FrequencyPenalty: freqPenalty,
		PresencePenalty:  presPenalty,
		OnAuthRefresh:    c.makeAuthRefreshCallback(providerCfg),
	}
	call.resume = c.resumer(orch, call, c.probeEndpoint(providerCfg))
	return orch.RunWake(ctx, call, eligible)
}

// IsSummarizing implements Coordinator.
func (c *coordinator) IsSummarizing(sessionID string) bool {
	return c.getOrchestrator().IsSummarizing(sessionID)
}

// getOrchestrator returns the orchestrator session agent, reading under lock.
func (c *coordinator) getOrchestrator() SessionAgent {
	c.orchestratorMu.RLock()
	defer c.orchestratorMu.RUnlock()
	return c.orchestrator
}

// buildAgent constructs a SessionAgent for the named agent at the given depth.
// rootDepth is the top-level agent; depth decreases with each delegation
// level. waitForMCP controls whether the tool-building goroutine waits for
// MCP initialisation to complete before building the tool list; pass false
// for the eager startup build (Run will wait and rebuild) and true for
// lazily-built specialist agents.
func (c *coordinator) buildAgent(ctx context.Context, agentName string, agentCfg config.Agent, depth int, waitForMCP bool) (SessionAgent, error) {
	isSubAgent := !c.userFacing(agentName, depth)

	large, small, err := c.buildAgentModels(ctx, agentCfg)
	if err != nil {
		return nil, err
	}

	slog.Debug("Resolved agent model",
		"agent", agentName,
		"model", large.ModelCfg.Provider+"/"+large.ModelCfg.Model,
		"reasoning_effort", effectiveReasoningEffort(large),
		"think", large.ModelCfg.Think,
		"depth", depth,
	)

	largeProviderCfg, _ := c.cfg.Config().Providers.Get(large.ModelCfg.Provider)
	// Only top-level sessions are woken, so only the orchestrator reports
	// idleness.
	var onIdle func(string)
	var shellWakes func() bool
	var backgroundTasks func(string) []BackgroundTask
	if depth == c.rootDepth() {
		onIdle = c.onIdle
		shellWakes = c.jobWakeEnabled
		backgroundTasks = c.RunningBackgroundTasks
	}
	var startedOn func(context.Context, string) string
	if agentName == config.AgentLead {
		startedOn = c.leadStartedOn
	}
	var chiefCache *hourCache
	if c.isChief(agentName, depth) {
		chiefCache = c.hourCache
	}
	result := NewSessionAgent(SessionAgentOptions{
		admission:            c.admission,
		restarts:             c.restarts,
		runningSteps:         c.runningSteps,
		LargeModel:           large,
		SmallModel:           small,
		SystemPromptPrefix:   largeProviderCfg.SystemPromptPrefix,
		SystemPrompt:         "",
		Depth:                depth,
		IsSubAgent:           isSubAgent,
		DisableAutoSummarize: c.cfg.Config().Options.DisableAutoSummarize,
		IsYolo:               c.permissions.YoloLevel() != config.YoloOff,
		Sessions:             c.sessions,
		Messages:             c.messages,
		Tools:                nil,
		Notify:               c.notify,
		ProviderConfig:       largeProviderCfg,
		JobEvents:            c.jobEvents,
		OnIdle:               onIdle,
		ShellWakes:           shellWakes,
		LeadWakeBudget:       c.isChief(agentName, depth),
		hourCache:            chiefCache,
		ChiefSummary:         c.isChief(agentName, depth),
		BackgroundTasks:      backgroundTasks,
		StartedOn:            startedOn,
		OnQuestionsChanged:   c.publishQuestions,
		OnQuestionsRead:      c.questionsRead,
		UsageRecorder:        c.usageRecorder,
		Secrets:              c.secrets,
		AgentName:            agentName,
		WorkingDir:           c.cfg.WorkingDir(),
		CheckDiagrams:        !isSubAgent && c.cfg.DiagramFixEnabled(),
	})

	// Capture values needed in goroutines.
	largeProvider := large.Model.Provider()
	largeModel := large.Model.Model()

	// Use a local errgroup so the agent is fully initialised (prompt + tools)
	// before it is returned to the caller. This avoids the shared-errgroup
	// reuse hazard and ensures each buildAgent call is self-contained.
	var wg errgroup.Group

	wg.Go(func() error {
		p, buildErr := c.buildPrompt(agentName, agentCfg, depth)
		if buildErr != nil {
			return buildErr
		}
		systemPrompt, buildErr := p.Build(ctx, largeProvider, largeModel, c.cfg)
		if buildErr != nil {
			return buildErr
		}
		result.SetSystemPrompt(systemPrompt)
		return nil
	})

	wg.Go(func() error {
		// The eager startup build (waitForMCP=false) skips this wait:
		// coordinator.Run waits for MCP init and rebuilds the tool list
		// via UpdateModels before the first turn, so blocking TUI
		// startup here is redundant. Lazily-built agents keep the wait
		// so their first tool list is complete regardless of call order.
		if waitForMCP {
			if err := toolsmcp.WaitForInit(ctx); err != nil {
				return err
			}
		}
		agentTools, listing, buildErr := c.buildTools(ctx, agentCfg, depth)
		if buildErr != nil {
			return buildErr
		}
		result.SetTools(agentTools)
		result.SetMCPListing(listing)
		return nil
	})

	if err := wg.Wait(); err != nil {
		return nil, err
	}

	return result, nil
}

// buildPrompt constructs the system prompt for the given agent name and config
// at depth. Orchestrators and leads use orchestratorPrompt; all others use
// specialistPrompt. It snapshots coordinator fields under RLock to avoid races
// with ReloadPlugins.
func (c *coordinator) buildPrompt(agentName string, agentCfg config.Agent, depth int) (*prompt.Prompt, error) {
	c.orchestratorMu.RLock()
	activeSkills := c.activeSkills
	agentMDs := c.agentMDs
	agentConfigs := c.agentConfigs
	cmds := c.commands
	c.orchestratorMu.RUnlock()
	return c.buildPromptWithState(agentName, agentCfg, depth, activeSkills, agentMDs, agentConfigs, cmds)
}

func (c *coordinator) buildPromptWithState(
	agentName string,
	agentCfg config.Agent,
	depth int,
	activeSkills []*skills.Skill,
	agentMDs map[string]prompt.AgentMD,
	agentConfigs map[string]config.Agent,
	cmds []commands.CustomCommand,
) (*prompt.Prompt, error) {
	opts := []prompt.Option{
		prompt.WithWorkingDir(c.cfg.WorkingDir()),
		prompt.WithAllowedSkills(agentCfg.AllowedSkills),
		prompt.WithAvailableSkills(activeSkills),
	}

	cfg := c.cfg.Config()
	// buildTools reports an invalid AllowedTools filter.
	access, _ := newToolAccess(agentCfg, cfg.Options)
	opts = append(opts,
		prompt.WithViewToolAvailable(access.allowsTool(tools.ViewToolName)),
		prompt.WithValidateMermaidAvailable(access.allowsTool(tools.ValidateMermaidToolName)),
	)

	if isOrchestratorRole(agentName) {
		// Build agents block and delegation workflow from parsed .md files.
		agentsBlock, delegationWorkflow := buildOrchestratorBlocksFromState(agentMDs, agentConfigs, cfg.MCP, cfg.Options)
		opts = append(
			opts,
			prompt.WithAgentsBlock(agentsBlock),
			prompt.WithDelegationWorkflow(delegationWorkflow),
			prompt.WithAppendPrompt(joinSections(c.roleSection(agentName, depth, cmds), agentCfg.AppendPrompt)),
		)
		return orchestratorPrompt(opts...)
	}

	// Specialist: include agent body if available.
	agentBody := ""
	if md, ok := agentMDs[agentName]; ok {
		agentBody = md.Body
	}
	opts = append(
		opts,
		prompt.WithAgentBody(agentBody),
		prompt.WithAppendPrompt(agentCfg.AppendPrompt),
	)
	return specialistPrompt(opts...)
}

// buildOrchestratorBlocksFromState generates the AgentsBlock and
// DelegationWorkflow strings for the orchestrator prompt from the parsed
// agent .md files, excluding agents that are not in the active agentConfigs.
// Each agent's MCP servers follow the same access rules as its tools, so
// anvil.json overrides apply, limited to the servers configured in mcps.
func buildOrchestratorBlocksFromState(
	agentMDs map[string]prompt.AgentMD,
	agentConfigs map[string]config.Agent,
	mcps config.MCPs,
	opts *config.Options,
) (agentsBlock, delegationWorkflow string) {
	activeAgents := make([]prompt.AgentMD, 0, len(agentMDs))
	for name, md := range agentMDs {
		// Only include agents that are configured, not the orchestrator
		// itself, and not branch summarizers, which the user runs.
		agentCfg, ok := agentConfigs[name]
		if !ok || isOrchestratorRole(name) || md.BranchSummarizer {
			continue
		}
		// An invalid AllowedTools filter allows every built-in tool here too;
		// buildTools logs it.
		access, _ := newToolAccess(agentCfg, opts)
		md.ReachableMCPs = access.reachableMCPs(mcps)
		activeAgents = append(activeAgents, md)
	}
	// Sort for deterministic prompt output.
	slices.SortFunc(activeAgents, func(a, b prompt.AgentMD) int {
		return strings.Compare(a.Name, b.Name)
	})
	return prompt.BuildAgentsBlock(activeAgents), prompt.BuildDelegationWorkflow(activeAgents)
}

// getOrBuildAgent returns a cached sub-agent by name or lazily builds one.
// A mutex ensures only one goroutine builds the agent even under concurrent
// delegation; a second caller will hit the fast-path re-check after the lock.
// The cache key includes depth because depth controls whether the task
// delegation tool is included (depth > 1). Without depth in the key, an
// agent cached at depth=2 (with task tool) would be incorrectly served to a
// caller at depth=1 (where delegation must be blocked).
// When modelOverride is non-empty, a separate cache entry is used keyed by
// "agentName|depth|modelOverride".
func (c *coordinator) getOrBuildAgent(ctx context.Context, agentName string, depth int, modelOverride string) (SessionAgent, error) {
	cacheKey := fmt.Sprintf("%s|%d", agentName, depth)
	if modelOverride != "" {
		cacheKey = fmt.Sprintf("%s|%d|%s", agentName, depth, modelOverride)
	}
	return c.getOrBuild(cacheKey, agentName, func(agentCfg config.Agent) (SessionAgent, error) {
		// Apply model override to a copy of the agent config when requested.
		if modelOverride != "" {
			agentCfg.Model = modelOverride
		}
		// Lazily-built specialist agents pass waitForMCP=true: by the time a
		// specialist is requested (via the task tool during a Run), MCP init has
		// already completed, so the wait is instant in practice, but keeping it
		// explicit makes correctness independent of that call-order assumption.
		return c.buildAgent(ctx, agentName, agentCfg, depth, true)
	})
}

// getOrBuild returns the agent cached under cacheKey, or builds it from
// agentName's config and caches it. Only one goroutine builds at a time.
func (c *coordinator) getOrBuild(cacheKey, agentName string, build func(config.Agent) (SessionAgent, error)) (SessionAgent, error) {
	if existing, ok := c.agents.Get(cacheKey); ok {
		return existing, nil
	}

	c.agentBuildMu.Lock()
	defer c.agentBuildMu.Unlock()

	// Double-check after acquiring the lock.
	if existing, ok := c.agents.Get(cacheKey); ok {
		return existing, nil
	}

	c.orchestratorMu.RLock()
	agentCfg, ok := c.agentConfigs[agentName]
	gen := c.agentsGen
	c.orchestratorMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("agent %q not configured", agentName)
	}

	built, err := build(agentCfg)
	if err != nil {
		return nil, err
	}
	c.cacheAgent(cacheKey, gen, built)
	return built, nil
}

// cacheAgent caches a built sub-agent unless a plugin reload happened since
// gen was read. The compare and Set share one critical section so they
// can't interleave with ReloadPlugins' Reset. It reports whether the agent
// was cached.
func (c *coordinator) cacheAgent(cacheKey string, gen uint64, built SessionAgent) bool {
	c.orchestratorMu.RLock()
	defer c.orchestratorMu.RUnlock()
	if c.agentsGen != gen {
		return false
	}
	c.agents.Set(cacheKey, built)
	return true
}

// orchestratorConfig returns the orchestrator's agent config, read under
// orchestratorMu.
func (c *coordinator) orchestratorConfig() (config.Agent, bool) {
	c.orchestratorMu.RLock()
	defer c.orchestratorMu.RUnlock()
	agentCfg, ok := c.agentConfigs[config.AgentOrchestrator]
	return agentCfg, ok
}

// buildTools assembles the tool set for an agent at the given delegation depth.
// At depth ≤ 1 the task delegation tool is excluded.
// AllowedTools is applied via ParseFilterList; AllowedMCP is applied per server.
// It snapshots coordinator fields under RLock to avoid races with ReloadPlugins.
func (c *coordinator) buildTools(ctx context.Context, agent config.Agent, depth int) ([]fantasy.AgentTool, mcpListing, error) {
	c.orchestratorMu.RLock()
	allSkills := c.allSkills
	activeSkills := c.activeSkills
	skillTracker := c.skillTracker
	agentMDs := c.agentMDs
	plugins := c.plugins
	c.orchestratorMu.RUnlock()
	return c.buildToolsWithState(ctx, agent, depth, allSkills, activeSkills, skillTracker, agentMDs, plugins)
}

func (c *coordinator) buildToolsWithState(
	ctx context.Context,
	agent config.Agent,
	depth int,
	allSkills []*skills.Skill,
	activeSkills []*skills.Skill,
	skillTracker *skills.Tracker,
	agentMDs map[string]prompt.AgentMD,
	plugins []*plugin.Plugin,
) ([]fantasy.AgentTool, mcpListing, error) {
	isSubAgent := !c.userFacing(agent.ID, depth)

	logFile := filepath.Join(c.cfg.Config().Options.ProjectDirectory, "logs", "anvil.log")

	hookRunner := newPreToolUseRunner(c.cfg.Config().Hooks[hooks.EventPreToolUse], c.cfg.WorkingDir(), isSubAgent)

	// Assemble the full candidate tool set (before AllowedTools filtering).
	var candidateTools []fantasy.AgentTool

	// Add the task delegation tool if depth allows and the agent has delegates.
	if depth > 1 && (isOrchestratorRole(agent.ID) || len(agentMDs[agent.ID].DelegatesTo) > 0) {
		taskTool, err := c.taskTool(ctx, agent.ID, depth)
		if err != nil {
			return nil, mcpListing{}, err
		}
		candidateTools = append(candidateTools, taskTool)
	}

	// Add the agentic_fetch tool to the candidate set; filtering via AllowedTools applies below.
	webClient := tools.NewWebClient(c.resolveSecretOnce(GitHubTokenSecretKind, c.cfg.Config().Tools.Fetch.GitHubToken))
	agenticFetch, err := c.agenticFetchTool(ctx, webClient)
	if err != nil {
		return nil, mcpListing{}, err
	}
	spillDataDir := config.GlobalDataDir()
	jobOpts := tools.JobToolOptions{Events: c.jobEvents, Archive: c.jobArchive, SpillDir: spillDataDir}
	var fileOpts []tools.FileToolOption
	if c.dirCheck != nil {
		fileOpts = append(fileOpts, tools.WithDirCheck(c.dirCheck))
	}
	candidateTools = append(
		candidateTools,
		agenticFetch,
		c.bashTool(agent.ID, depth, spillDataDir),
		tools.NewAnvilInfoTool(c.cfg, c.lspManager, allSkills, activeSkills, skillTracker, c.MCPRoutes),
		tools.NewAnvilLogsTool(logFile),
		tools.NewJobOutputTool(jobOpts),
		tools.NewJobKillTool(jobOpts),
		tools.NewJobListTool(jobOpts),
		tools.NewDownloadTool(c.permissions, c.cfg.WorkingDir(), nil),
		tools.NewEditTool(c.lspManager, c.permissions, c.filetracker, c.cfg.WorkingDir(), fileOpts...),
		tools.NewMultiEditTool(c.lspManager, c.permissions, c.filetracker, c.cfg.WorkingDir(), fileOpts...),
		tools.NewFetchTool(c.permissions, c.cfg.WorkingDir(), webClient),
		tools.NewGlobTool(c.cfg.WorkingDir(), c.cfg.Config().Tools.Glob),
		tools.NewGrepTool(c.cfg.WorkingDir(), c.cfg.Config().Tools.Grep),
		tools.NewLsTool(c.permissions, c.cfg.WorkingDir(), c.cfg.Config().Tools.Ls),
		tools.NewSourcegraphTool(nil),
		c.todosTool(agent.ID, depth),
		tools.NewValidateMermaidTool(c.permissions, c.cfg.WorkingDir(), []string{shell.SpillDir(spillDataDir)}, trustedReadPaths(c.cfg.Config(), plugins)...),
		tools.NewViewTool(c.lspManager, c.permissions, c.filetracker, skillTracker, activeSkills, []string{shell.SpillDir(spillDataDir)}, c.cfg.WorkingDir(), trustedReadPaths(c.cfg.Config(), plugins)...),
		tools.NewWriteTool(c.lspManager, c.permissions, c.filetracker, c.cfg.WorkingDir(), fileOpts...),
	)

	// Add LSP tools if user has configured LSPs or auto_lsp is enabled (nil or true).
	if len(c.cfg.Config().LSP) > 0 || c.cfg.Config().Options.AutoLSP == nil || *c.cfg.Config().Options.AutoLSP {
		candidateTools = append(
			candidateTools,
			tools.NewDiagnosticsTool(c.lspManager),
			tools.NewReferencesTool(c.lspManager),
			tools.NewLSPRestartTool(c.lspManager),
			tools.NewSymbolsTool(c.lspManager),
			tools.NewDefinitionTool(c.lspManager),
			tools.NewCallHierarchyTool(c.lspManager),
			tools.NewRenameTool(c.lspManager, c.permissions, c.filetracker, c.cfg.WorkingDir()),
		)
	}

	if len(c.cfg.Config().MCP) > 0 {
		candidateTools = append(
			candidateTools,
			tools.NewListMCPResourcesTool(c.cfg, c.permissions),
			tools.NewReadMCPResourceTool(c.cfg, c.permissions),
		)
	}

	access, err := newToolAccess(agent, c.cfg.Config().Options)
	if err != nil {
		slog.Warn("Invalid AllowedTools filter for agent; falling back to all tools", "agent", agent.Name, "error", err)
	}
	var filteredTools []fantasy.AgentTool
	for _, t := range candidateTools {
		if access.allowsTool(t.Info().Name) {
			filteredTools = append(filteredTools, t)
		}
	}

	filteredTools = append(filteredTools, c.roleTools(agent.ID, depth)...)
	filteredTools = append(filteredTools, c.leadTools(agent.ID, depth)...)

	mcpTools := c.newAgentMCPTools(access, hookRunner)
	listed, listing := mcpTools.listed()
	filteredTools = append(filteredTools, listed...)

	filteredTools = mcpTools.wrap(filteredTools)

	// call_mcp_tool is not hook-wrapped: the inner tool it runs is, so a
	// hook fires once per call, under the inner name.
	for _, tool := range mcpTools.catalogueTools() {
		if tool.Info().Name == tools.CallMCPToolToolName {
			filteredTools = append(filteredTools, tool)
		} else {
			filteredTools = append(filteredTools, mcpTools.wrap([]fantasy.AgentTool{tool})...)
		}
	}
	slices.SortFunc(filteredTools, func(a, b fantasy.AgentTool) int {
		return strings.Compare(a.Info().Name, b.Info().Name)
	})

	return filteredTools, listing, nil
}

// buildAgentModels resolves the large and small models for an agent.
// If agentCfg.Model is set it is used for the large model via ResolveAgentModel;
// otherwise the global large model is used. The small model always comes from
// the global small model config.
func (c *coordinator) buildAgentModels(ctx context.Context, agentCfg config.Agent) (Model, Model, error) {
	if selected, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && agentCfg.ID == config.AgentOrchestrator {
		return c.buildResolvedAgentModels(ctx, selected.large, selected.small, false)
	}
	// A new lead starts on the chief's model and effort; a resumed one
	// keeps its stored model, which arrives as an override.
	if selected, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && agentCfg.ID == config.AgentLead && c.leadOnChiefModel(agentCfg) {
		return c.buildResolvedAgentModels(ctx, selected.large, selected.small, true)
	}
	// Resolve large model — per-agent if configured, else global large.
	largeModelCfg, err := config.ResolveAgentModel(agentCfg, c.cfg.Config())
	if err != nil {
		// Fall back to global large model on resolution failure. Warn loudly:
		// a typo in agent frontmatter would otherwise silently promote a cheap
		// specialist onto the (expensive) orchestrator model.
		slog.Warn("Failed to resolve agent model; falling back to the global large model",
			"agent", agentCfg.ID,
			"configured_model", agentCfg.Model,
			"error", err,
		)
		var globalOk bool
		largeModelCfg, globalOk = c.cfg.Config().Models[config.SelectedModelTypeLarge]
		if !globalOk {
			return Model{}, Model{}, errLargeModelNotSelected
		}
	}

	smallModelCfg, ok := c.cfg.Config().Models[config.SelectedModelTypeSmall]
	if !ok {
		return Model{}, Model{}, errSmallModelNotSelected
	}

	return c.buildResolvedAgentModels(ctx, largeModelCfg, smallModelCfg, agentCfg.ID != config.AgentOrchestrator)
}

// buildAgenticFetchModel builds the (fetch, small) model pair for the
// agentic_fetch sub-agent. tools.agentic_fetch.model wins when it
// resolves; otherwise the global small model is used, so a bad override
// degrades instead of failing.
func (c *coordinator) buildAgenticFetchModel(ctx context.Context) (Model, Model, error) {
	cfg := c.cfg.Config()
	smallModelCfg, ok := cfg.Models[config.SelectedModelTypeSmall]
	if !ok {
		return Model{}, Model{}, errSmallModelNotSelected
	}
	fetchModelCfg, err := config.ResolveAgenticFetchModel(cfg)
	if err != nil {
		slog.Warn("Failed to resolve agentic_fetch model; falling back to the global small model",
			"configured_model", cfg.Tools.AgenticFetch.Model,
			"error", err,
		)
		fetchModelCfg = smallModelCfg
	}
	return c.buildResolvedAgentModels(ctx, fetchModelCfg, smallModelCfg, true)
}

func (c *coordinator) buildResolvedAgentModels(ctx context.Context, largeModelCfg, smallModelCfg config.SelectedModel, isSubAgent bool) (Model, Model, error) {
	largeProviderCfg, ok := c.cfg.Config().Providers.Get(largeModelCfg.Provider)
	if !ok {
		return Model{}, Model{}, errLargeModelProviderNotConfigured
	}

	largeProvider, err := c.buildProvider(largeProviderCfg, largeModelCfg, isSubAgent)
	if err != nil {
		return Model{}, Model{}, err
	}

	smallProviderCfg, ok := c.cfg.Config().Providers.Get(smallModelCfg.Provider)
	if !ok {
		return Model{}, Model{}, errSmallModelProviderNotConfigured
	}

	smallProvider, err := c.buildProvider(smallProviderCfg, smallModelCfg, true)
	if err != nil {
		return Model{}, Model{}, err
	}

	// A ChatGPT or Grok login serves its own catalog, which lives outside
	// Models; FindModel looks there first.
	largeCatwalkModel := largeProviderCfg.FindModel(largeModelCfg.Model)
	smallCatwalkModel := smallProviderCfg.FindModel(smallModelCfg.Model)

	if largeCatwalkModel == nil {
		return Model{}, Model{}, errLargeModelNotFound
	}

	if smallCatwalkModel == nil {
		return Model{}, Model{}, errSmallModelNotFound
	}

	largeModelID := largeModelCfg.Model
	smallModelID := smallModelCfg.Model

	if largeModelCfg.Provider == openrouter.Name && isExactoSupported(largeModelID) {
		largeModelID += ":exacto"
	}

	if smallModelCfg.Provider == openrouter.Name && isExactoSupported(smallModelID) {
		smallModelID += ":exacto"
	}

	largeModel, err := largeProvider.LanguageModel(ctx, largeModelID)
	if err != nil {
		return Model{}, Model{}, err
	}
	smallModel, err := smallProvider.LanguageModel(ctx, smallModelID)
	if err != nil {
		return Model{}, Model{}, err
	}

	// Bound every request so a hung provider fails instead of blocking the
	// session. Applied per request, so each retry gets a fresh budget.
	requestTimeout := c.cfg.Config().Options.GetRequestTimeout()
	largeModel = newRequestTimeoutModel(largeModel, requestTimeout)
	smallModel = newRequestTimeoutModel(smallModel, requestTimeout)
	// Outside the timeout, so scanning never counts against it.
	largeModel = newSecretMaskModel(largeModel, c.secrets)
	smallModel = newSecretMaskModel(smallModel, c.secrets)

	return Model{
		Model:      largeModel,
		CatwalkCfg: *largeCatwalkModel,
		ModelCfg:   largeModelCfg,
		FlatRate:   largeProviderCfg.FlatRate,
		authToken:  largeProviderCfg.OAuthAccessToken(),
	}, Model{
		Model:      smallModel,
		CatwalkCfg: *smallCatwalkModel,
		ModelCfg:   smallModelCfg,
		FlatRate:   smallProviderCfg.FlatRate,
	}, nil
}

func isExactoSupported(modelID string) bool {
	supportedModels := []string{
		"moonshotai/kimi-k2-0905",
		"deepseek/deepseek-v3.1-terminus",
		"z-ai/glm-4.6",
		"openai/gpt-oss-120b",
		"qwen/qwen3-coder",
	}
	return slices.Contains(supportedModels, modelID)
}

func (c *coordinator) Cancel(sessionID string) {
	c.getOrchestrator().Cancel(sessionID)
}

func (c *coordinator) CancelAll() {
	c.getOrchestrator().CancelAll()
}

func (c *coordinator) ClearQueue(sessionID string) {
	c.admission.clear(sessionID)
}

// IsBusy reports whether any run is active or any background task call is
// running, including one between attempts.
func (c *coordinator) IsBusy() bool {
	return c.background.count() > 0 || c.getOrchestrator().IsBusy()
}

// IsForegroundBusy implements Coordinator.
func (c *coordinator) IsForegroundBusy() bool {
	if chiefID := c.chiefID(); chiefID != "" {
		return c.IsSessionBusy(chiefID)
	}
	return c.IsBusy()
}

// RunInSession implements Coordinator.
func (c *coordinator) RunInSession(ctx context.Context, sessionID string, fn func(ctx context.Context) error) error {
	_, err := c.admission.submitAwait(ctx, sessionID, submission{silent: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
		return nil, fn(ctx)
	}})
	return err
}

// Hold implements Coordinator.
func (c *coordinator) Hold(ctx context.Context, sessionIDs []string) (release func(), err error) {
	return c.admission.hold(ctx, sessionIDs)
}

func (c *coordinator) ReserveSession(sessionID string) (release func()) {
	return c.admission.reserve([]string{sessionID})
}

func (c *coordinator) IsSessionBusy(sessionID string) bool {
	return c.getOrchestrator().IsSessionBusy(sessionID)
}

func (c *coordinator) DeferredToolCalls(sessionID string) []string {
	return c.admission.deferredCalls(sessionID)
}

func (c *coordinator) IsStepRunning(assistantMessageID string) bool {
	_, ok := c.runningSteps.Get(assistantMessageID)
	return ok
}

func (c *coordinator) Model() Model {
	return c.getOrchestrator().Model()
}

// UpdateModels rebuilds the orchestrator with the latest model config and
// clears the lazy agent map so sub-agents are rebuilt on next delegation.
func (c *coordinator) UpdateModels(ctx context.Context) error {
	// A ChatGPT or Grok login whose catalog fetch failed at sign-in would
	// leave its models missing; fill it in. A no-op once it exists.
	c.cfg.RefetchMissingSubscriptionModels(ctx)

	orchestratorCfg, ok := c.orchestratorConfig()
	if !ok {
		return errOrchestratorAgentNotConfigured
	}

	// Rebuild the orchestrator models.
	large, small, err := c.buildAgentModels(ctx, orchestratorCfg)
	if err != nil {
		return err
	}

	orch := c.getOrchestrator()
	orch.SetModels(large, small)

	// Update provider config so the agent sees the refreshed token.
	if largeProviderCfg, ok := c.cfg.Config().Providers.Get(large.ModelCfg.Provider); ok {
		orch.SetProviderConfig(largeProviderCfg)
	}

	agentTools, listing, err := c.buildTools(ctx, orchestratorCfg, c.rootDepth())
	if err != nil {
		return err
	}
	orch.SetTools(agentTools)
	orch.SetMCPListing(listing)

	// Invalidate lazily-built agents so they rebuild with new model config.
	c.agents.Reset(make(map[string]SessionAgent))

	return nil
}

// RefreshMCPTools rebuilds the orchestrator's tool list after an MCP
// server has been (re)connected, and pushes it to the live agent so the
// same run's next PrepareStep sees the new tools.
//
// NOTE: This only updates the orchestrator agent. Sub-agents (task
// agents) are not updated and will not see the new tools until
// rebuilt. This is an accepted limitation: sub-agents are short-lived
// and rarely need newly-connected MCP tools mid-run.
func (c *coordinator) RefreshMCPTools(ctx context.Context, name string) error {
	orchestratorCfg, ok := c.orchestratorConfig()
	if !ok {
		return errOrchestratorAgentNotConfigured
	}

	agentTools, listing, err := c.buildTools(ctx, orchestratorCfg, c.rootDepth())
	if err != nil {
		return fmt.Errorf("rebuild tools after connecting MCP %s: %w", name, err)
	}

	orch := c.getOrchestrator()
	orch.SetTools(agentTools)
	orch.SetMCPListing(listing)
	return nil
}

func (c *coordinator) QueuedPrompts(sessionID string) int {
	return c.admission.queuedCount(sessionID)
}

func (c *coordinator) QueuedItems(sessionID string) []QueuedItem {
	return c.admission.queuedItems(sessionID)
}

func (c *coordinator) QueuedPromptsTotal() int { return c.admission.queuedTotal() }

func (c *coordinator) QueuedItemsBySession() map[string][]QueuedItem {
	return c.admission.queuedItemsBySession()
}

func (c *coordinator) RemoveQueued(sessionID, itemID string) (QueuedInput, error) {
	return c.admission.removeQueued(sessionID, itemID)
}

func (c *coordinator) EditQueued(sessionID, itemID string) (QueuedInput, error) {
	return c.admission.editQueued(sessionID, itemID)
}

func (c *coordinator) MoveQueued(sessionID, itemID string, delta int) error {
	return c.admission.moveQueued(sessionID, itemID, delta)
}

func (c *coordinator) SetQueuePaused(sessionID string, paused bool) {
	c.admission.setPaused(sessionID, paused)
	// The chief's wakes are held while its queue is paused.
	if !paused && c.onIdle != nil && c.chiefMode() && sessionID == c.chiefID() {
		c.onIdle(sessionID)
	}
}

func (c *coordinator) QueuePaused(sessionID string) bool { return c.admission.paused(sessionID) }

func (c *coordinator) EndQueueEdit(sessionID string) { c.admission.endEdit(sessionID) }

func (c *coordinator) ForgetSession(sessionID string) { c.admission.forget(sessionID) }

func (c *coordinator) SetQueueDialogOpen(sessionID string, open bool) {
	c.admission.setDialogOpen(sessionID, open)
}

// SetQueueObserver implements QueueObservable.
func (c *coordinator) SetQueueObserver(fn func(sessionID string)) {
	c.admission.setQueueObserver(fn)
}

func (c *coordinator) SetClaimObserver(fn func()) {
	c.admission.setClaimObserver(fn)
}

// ClaimedSessions implements ClaimObservable.
func (c *coordinator) ClaimedSessions() []string {
	return c.admission.claimedSessions()
}

func (c *coordinator) Summarize(ctx context.Context, sessionID string) error {
	if err := c.refuseRun(ctx, sessionID); err != nil {
		return err
	}
	release, err := c.admit(ctx)
	if err != nil {
		return err
	}
	defer release()

	_, err = c.admission.submit(ctx, sessionID, submission{exclusive: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) { return nil, c.summarizeOwned(ctx, sessionID) }})
	return err
}

func (c *coordinator) summarizeOwned(ctx context.Context, sessionID string) error {
	orch := c.getOrchestrator()
	providerCfg, ok := c.cfg.Config().Providers.Get(orch.Model().ModelCfg.Provider)
	if !ok {
		return errModelProviderNotConfigured
	}

	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		slog.Error("Failed to refresh OAuth2 token before summarize. Proceeding with existing token.", "error", err)
	}

	sent := orch.Model().authToken
	summarize := func() error {
		return orch.Summarize(ctx, sessionID, getProviderOptions(orch.Model(), providerCfg))
	}

	err := summarize()
	if err != nil && c.isUnauthorized(err) {
		if retryErr := c.retryAfterUnauthorized(ctx, providerCfg, sent); retryErr == nil {
			return summarize()
		}
	}

	return err
}

// RegenerateTitle loads the conversation for the given session and
// regenerates the title using the full context. It always sets
// titleIsCustom to false.
func (c *coordinator) RegenerateTitle(ctx context.Context, sessionID string) error {
	msgs, err := c.messages.List(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("loading messages for title regeneration: %w", err)
	}
	if len(msgs) == 0 {
		return nil
	}

	orch := c.getOrchestrator()
	sa, ok := orch.(*sessionAgent)
	if !ok {
		return errors.New("orchestrator is not a *sessionAgent")
	}

	providerCfg, ok := c.cfg.Config().Providers.Get(orch.Model().ModelCfg.Provider)
	if !ok {
		return errModelProviderNotConfigured
	}

	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		slog.Error("Failed to refresh OAuth2 token before title regeneration. Proceeding with existing token.", "error", err)
	}

	sa.generateTitle(ctx, sessionID, msgs)
	return nil
}

// refreshTokenIfExpired proactively refreshes the OAuth token if it is
// approaching expiry. Anthropic tokens use a fixed 60-second window
// (anthropicoauth.NeedsRefresh); all other providers use the generic
// 10% margin from Token.IsExpired.
func (c *coordinator) CompleteSmall(ctx context.Context, system, prompt string) (string, string, error) {
	sa, ok := c.getOrchestrator().(*sessionAgent)
	if !ok {
		return "", "", errors.New("orchestrator is not a *sessionAgent")
	}
	if providerCfg, ok := c.cfg.Config().Providers.Get(sa.smallModel.Get().ModelCfg.Provider); ok {
		if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
			slog.Warn("Failed to refresh OAuth2 token before a small-model call. Proceeding with existing token.", "error", err)
		}
	}
	return sa.completeSmall(ctx, system, prompt)
}

func (c *coordinator) refreshTokenIfExpired(ctx context.Context, providerCfg config.ProviderConfig) error {
	if providerCfg.OAuthToken == nil {
		return nil
	}
	var needsRefresh bool
	if providerCfg.ID == string(catwalk.InferenceProviderAnthropic) {
		needsRefresh = anthropicoauth.NeedsRefresh(providerCfg.OAuthToken)
	} else {
		needsRefresh = providerCfg.OAuthToken.IsExpired()
	}
	if !needsRefresh {
		return nil
	}
	slog.Debug("Token needs to be refreshed", "provider", providerCfg.ID)
	return c.refreshOAuth2Token(ctx, providerCfg, providerCfg.OAuthAccessToken())
}

// retryAfterUnauthorized attempts to refresh credentials after receiving a 401
// for a request sent with the OAuth access token rejected, and returns nil
// if retry should be attempted.
func (c *coordinator) retryAfterUnauthorized(ctx context.Context, providerCfg config.ProviderConfig, rejected string) error {
	switch {
	case providerCfg.OAuthToken != nil:
		slog.Debug("Received 401. Refreshing token and retrying", "provider", providerCfg.ID)
		return c.refreshOAuth2Token(ctx, providerCfg, rejected)
	case strings.Contains(providerCfg.APIKeyTemplate, "$"):
		slog.Debug("Received 401. Refreshing API Key template and retrying", "provider", providerCfg.ID)
		return c.refreshApiKeyTemplate(ctx, providerCfg)
	default:
		return nil
	}
}

func (c *coordinator) isUnauthorized(err error) bool {
	var providerErr *fantasy.ProviderError
	return errors.As(err, &providerErr) && providerErr.StatusCode == http.StatusUnauthorized
}

// makeAuthRefreshCallback returns an OnAuthRefresh callback for fantasy that
// delegates to the coordinator's existing credential refresh logic. Returns
// nil if no refresh mechanism is configured for the provider.
//
// Refreshing inside fantasy's retry loop, rather than re-invoking the whole
// agent run, is what keeps a 401 from producing a duplicate assistant
// message.
func (c *coordinator) makeAuthRefreshCallback(providerCfg config.ProviderConfig) func(context.Context, string, *fantasy.ProviderError) error {
	if providerCfg.OAuthToken == nil && !strings.Contains(providerCfg.APIKeyTemplate, "$") {
		return nil
	}
	return func(ctx context.Context, rejected string, _ *fantasy.ProviderError) error {
		return c.retryAfterUnauthorized(ctx, providerCfg, rejected)
	}
}

// refreshOAuth2Token refreshes the provider's token after a 401 for a
// request sent with rejected, then rebuilds the orchestrator's models. When
// another session already replaced rejected, it only rebuilds.
func (c *coordinator) refreshOAuth2Token(ctx context.Context, providerCfg config.ProviderConfig, rejected string) error {
	if err := c.cfg.RefreshRejectedOAuthToken(ctx, config.ScopeGlobal, providerCfg.ID, rejected); err != nil {
		slog.Error("Failed to refresh OAuth token after 401 error", "provider", providerCfg.ID, "error", err)
		return err
	}
	if err := c.UpdateModels(ctx); err != nil {
		return err
	}
	return nil
}

func (c *coordinator) refreshApiKeyTemplate(ctx context.Context, providerCfg config.ProviderConfig) error {
	newAPIKey, err := c.cfg.Resolve(providerCfg.APIKeyTemplate)
	if err != nil {
		slog.Error("Failed to re-resolve API key after 401 error", "provider", providerCfg.ID, "error", err)
		return err
	}

	providerCfg.APIKey = newAPIKey
	c.cfg.Config().Providers.Set(providerCfg.ID, providerCfg)

	if err := c.UpdateModels(ctx); err != nil {
		return err
	}
	return nil
}

var errRefreshSubAgentModels = errors.New("refresh sub-agent models")

// subAgentCall prepares a non-interactive run of agent in a sub-session,
// refreshing credentials and the agent's models first when they changed.
func (c *coordinator) subAgentCall(ctx context.Context, agent SessionAgent, sessionID, prompt string) (SessionAgentCall, error) {
	model := agent.Model()
	maxTokens := model.outputLimit()

	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return SessionAgentCall{}, errModelProviderNotConfigured
	}

	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		slog.Error("Failed to refresh OAuth2 token before sub-agent execution. Proceeding with existing token.", "provider", providerCfg.ID, "error", err)
	}
	updatedProviderCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return SessionAgentCall{}, errModelProviderNotConfigured
	}
	// A model built before another session refreshed still sends the old
	// token, which that refresh revoked, so rebuild it.
	stale := model.authToken != updatedProviderCfg.OAuthAccessToken()
	if stale || updatedProviderCfg.APIKey != providerCfg.APIKey {
		if err := c.refreshSubAgentModels(ctx, agent); err != nil {
			return SessionAgentCall{}, fmt.Errorf("%w: %w", errRefreshSubAgentModels, err)
		}
	}
	providerCfg = updatedProviderCfg

	authRefresh := c.makeAuthRefreshCallback(providerCfg)
	if authRefresh != nil {
		refreshCredentials := authRefresh
		authRefresh = func(ctx context.Context, rejected string, providerErr *fantasy.ProviderError) error {
			if err := refreshCredentials(ctx, rejected, providerErr); err != nil {
				return err
			}
			return c.refreshSubAgentModels(ctx, agent)
		}
	}

	mergedOptions, temp, topP, topK, freqPenalty, presPenalty := mergeCallOptions(model, providerCfg)
	return SessionAgentCall{
		SessionID:        sessionID,
		Prompt:           prompt,
		MaxOutputTokens:  maxTokens,
		ProviderOptions:  mergedOptions,
		Temperature:      temp,
		TopP:             topP,
		TopK:             callTopK(providerCfg, topK),
		FrequencyPenalty: freqPenalty,
		PresencePenalty:  presPenalty,
		NonInteractive:   true,
		OnAuthRefresh:    authRefresh,
	}, nil
}

func (c *coordinator) refreshSubAgentModels(ctx context.Context, agent SessionAgent) error {
	model := agent.Model()
	smallModelCfg, ok := c.cfg.Config().Models[config.SelectedModelTypeSmall]
	if !ok {
		return errSmallModelNotSelected
	}
	large, small, err := c.buildResolvedAgentModels(ctx, model.ModelCfg, smallModelCfg, true)
	if err != nil {
		return err
	}
	model.Model = large.Model
	model.authToken = large.authToken
	agent.SetModels(model, small)
	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return errModelProviderNotConfigured
	}
	agent.SetProviderConfig(providerCfg)
	return nil
}

func subAgentOutput(result *fantasy.AgentResult) string {
	if result == nil {
		return ""
	}
	return result.Response.Content.Text()
}

// SkillStates returns a copy of the combined builtin and user skill
// discovery states captured at session start.
func (c *coordinator) SkillStates() []*skills.SkillState {
	c.orchestratorMu.RLock()
	defer c.orchestratorMu.RUnlock()
	return slices.Clone(c.skillStates)
}

// ActiveSkillByName returns the active skill with the given name, or nil if
// not found.
func (c *coordinator) ActiveSkillByName(name string) *skills.Skill {
	c.orchestratorMu.RLock()
	defer c.orchestratorMu.RUnlock()
	for _, s := range c.activeSkills {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// ReloadPlugins re-discovers all plugin content (skills, agents, commands)
// and rebuilds the orchestrator's system prompt and tools. The swap is
// atomic: if any step fails, the previous state is preserved. Lazy
// sub-agent caches are cleared so they rebuild on next use. Malformed
// manifests and unparsable agent files are skipped and returned as
// warnings; they don't fail the reload.
func (c *coordinator) ReloadPlugins(ctx context.Context) ([]PluginWarning, error) {
	cfg := c.cfg.Config()
	var pluginWarnings []PluginWarning
	collect := func(w PluginWarning) { pluginWarnings = append(pluginWarnings, w) }

	// 1. Discover plugins.
	plugins := plugin.DiscoverAll(cfg.Plugins, collect)

	// 2. Rebuild skills.
	newAll, newActive, newStates := discoverSkills(c.cfg, plugins)

	// 3. Rebuild agent MDs from embedded + plugins.
	newAgentMDs, err := discoverAgentMDs(agentMDFS, plugins, collect)
	if err != nil {
		return pluginWarnings, fmt.Errorf("reloading agent descriptions: %w", err)
	}

	// 4. Re-apply .md defaults to produce new agent configs.
	// SetupAgentsWithDefaults is pure; cfg.Agents is not mutated until
	// the atomic swap below.
	mdDefaults := agentDefaultsFromMDs(newAgentMDs)
	// SetupAgentsWithDefaults is a pure function; it returns a new map
	// without touching cfg.Agents. The defaults are only committed to the
	// store after every fallible step below has succeeded.
	newAgentConfigs := cfg.SetupAgentsWithDefaults(mdDefaults)

	// 5. Validate delegates_to.
	agentMDSlice := make([]prompt.AgentMD, 0, len(newAgentMDs))
	for _, md := range newAgentMDs {
		agentMDSlice = append(agentMDSlice, md)
	}
	errs, warnings := prompt.ValidateDelegatesTo(agentMDSlice, cfg.DisabledAgents)
	for _, w := range warnings {
		slog.Warn("Agent delegation warning on reload", "error", w)
	}
	if len(errs) > 0 {
		return pluginWarnings, fmt.Errorf("agent delegates_to validation failed on reload: %w", errors.Join(errs...))
	}

	// 6. Rebuild orchestrator prompt and tools against the proposed state before
	// swapping coordinator fields. Any failure below must leave the existing
	// runtime state intact.
	orchestratorCfg, ok := newAgentConfigs[config.AgentOrchestrator]
	if !ok {
		return pluginWarnings, errOrchestratorAgentNotConfigured
	}

	orch := c.getOrchestrator()
	if orch == nil {
		return pluginWarnings, errOrchestratorAgentNotConfigured
	}

	newSkillTracker := skills.NewTracker(newActive)
	newAgentConfigs = c.withLeadAgent(newAgentConfigs)
	newCommands := c.loadChiefCommands(plugins)
	p, err := c.buildPromptWithState(config.AgentOrchestrator, orchestratorCfg, c.rootDepth(), newActive, newAgentMDs, newAgentConfigs, newCommands)
	if err != nil {
		return pluginWarnings, fmt.Errorf("rebuilding orchestrator prompt: %w", err)
	}

	large := orch.Model()
	systemPrompt, err := p.Build(ctx, large.Model.Provider(), large.Model.Model(), c.cfg)
	if err != nil {
		return pluginWarnings, fmt.Errorf("building orchestrator system prompt: %w", err)
	}

	agentTools, listing, err := c.buildToolsWithState(ctx, orchestratorCfg, c.rootDepth(), newAll, newActive, newSkillTracker, newAgentMDs, plugins)
	if err != nil {
		return pluginWarnings, fmt.Errorf("rebuilding orchestrator tools: %w", err)
	}

	// 7. Commit the new agent defaults through the store, which publishes
	// a Config whose Agents include them, then atomically swap coordinator
	// state.
	c.cfg.SetAgentDefaults(mdDefaults)
	newAgentConfigs = c.withLeadAgent(c.cfg.Config().Agents)
	c.orchestratorMu.Lock()
	c.allSkills = newAll
	c.activeSkills = newActive
	c.skillStates = newStates
	c.skillTracker = newSkillTracker
	c.agentConfigs = newAgentConfigs
	c.agentMDs = newAgentMDs
	c.plugins = plugins
	c.commands = newCommands
	// Clear lazy agent cache so sub-agents rebuild on next use, and bump
	// the generation so builds already in flight don't repopulate it.
	c.agentsGen++
	c.agents.Reset(make(map[string]SessionAgent))
	orch.SetSystemPrompt(systemPrompt)
	orch.SetTools(agentTools)
	orch.SetMCPListing(listing)
	c.orchestratorMu.Unlock()

	slog.Info("Plugin reload complete",
		"skills", len(newActive),
		"agents", len(newAgentConfigs)-1, // exclude orchestrator
		"plugins", len(plugins),
		"warnings", len(pluginWarnings))
	return pluginWarnings, nil
}

// mergeSkillsPaths returns a combined slice of user-configured skills paths
// and each plugin's skills directory (when non-empty).
func mergeSkillsPaths(userPaths []string, plugins []*plugin.Plugin) []string {
	merged := slices.Clone(userPaths)
	for _, p := range plugins {
		if p.SkillsPath != "" {
			merged = append(merged, p.SkillsPath)
		}
	}
	return merged
}

// trustedReadPaths returns the directories the view tool reads without a
// permission prompt: skill directories and command directories, so skills
// and commands can both load their bundled resources.
func trustedReadPaths(cfg *config.Config, plugins []*plugin.Plugin) []string {
	return append(mergeSkillsPaths(cfg.Options.SkillsPaths, plugins), commands.SourcePaths(cfg, plugins)...)
}

// discoverSkills runs the skill discovery pipeline and returns both the
// pre-filter (all discovered, after dedup) and post-filter (active) lists,
// plus the combined per-file discovery states. It also emits a single
// diagnostic log line summarising the outcome to help track skill-loading
// health over time.
func discoverSkills(cfg *config.ConfigStore, plugins []*plugin.Plugin) (allSkills, activeSkills []*skills.Skill, allStates []*skills.SkillState) {
	builtin, builtinStates := skills.DiscoverBuiltinWithStates()
	discovered := append([]*skills.Skill(nil), builtin...)
	allStates = append(allStates, builtinStates...)

	// Discover skills from plugins in reverse config order so that the first-
	// configured plugin has highest priority (appears last in the slice, and
	// Deduplicate keeps the last occurrence).
	for i := len(plugins) - 1; i >= 0; i-- {
		p := plugins[i]
		if p.SkillsPath == "" {
			continue
		}
		pluginSkills, pluginStates := skills.DiscoverWithStates([]string{p.SkillsPath})
		// Tag each skill with its plugin source.
		for _, s := range pluginSkills {
			s.Source = "plugin:" + p.Name
		}
		discovered = append(discovered, pluginSkills...)
		allStates = append(allStates, pluginStates...)
	}

	var userStates []*skills.SkillState
	var userPaths []string

	opts := cfg.Config().Options
	if opts != nil && len(opts.SkillsPaths) > 0 {
		userPaths = make([]string, 0, len(opts.SkillsPaths))
		for _, pth := range opts.SkillsPaths {
			expanded := home.Long(pth)
			if strings.HasPrefix(expanded, "$") {
				if resolved, err := cfg.Resolver().ResolveValue(expanded); err == nil {
					expanded = resolved
				}
			}
			userPaths = append(userPaths, expanded)
		}
		var userSkills []*skills.Skill
		userSkills, userStates = skills.DiscoverWithStates(userPaths)
		discovered = append(discovered, userSkills...)
		allStates = append(allStates, userStates...)
	}

	plugin.DetectCollisions(discovered)
	allSkills = skills.Deduplicate(discovered)
	var disabledSkills []string
	if opts != nil {
		disabledSkills = opts.DisabledSkills
	}
	activeSkills = skills.Filter(allSkills, disabledSkills)

	allStates = skills.DeduplicateStates(allStates)

	slices.SortStableFunc(allStates, func(a, b *skills.SkillState) int {
		return strings.Compare(strings.ToLower(a.Path), strings.ToLower(b.Path))
	})
	skills.SetLatestStates(allStates)
	skills.PublishStates(allStates)

	logDiscoveryStats(builtin, builtinStates, userStates, userPaths, allSkills, activeSkills, disabledSkills)
	return allSkills, activeSkills, allStates
}

// logTurnSkillUsage emits a per-turn diagnostic line showing which skills
// (if any) were loaded during this turn and which looked relevant based on
// a cheap keyword match against the user prompt. The goal is to surface
// "should-have-loaded but didn't" situations for later analysis.
//
// Logged at Info level under component=skills; heavy fields are elided when
// there is nothing interesting to report.
func logTurnSkillUsage(
	sessionID string,
	prompt string,
	activeSkills []*skills.Skill,
	tracker *skills.Tracker,
	before []string,
) {
	if tracker == nil || len(activeSkills) == 0 {
		return
	}

	after := tracker.LoadedNames()

	beforeSet := make(map[string]bool, len(before))
	for _, n := range before {
		beforeSet[n] = true
	}
	var loadedThisTurn []string
	for _, n := range after {
		if !beforeSet[n] {
			loadedThisTurn = append(loadedThisTurn, n)
		}
	}

	slog.Info(
		"Skill turn summary",
		"component", "skills",
		"session_id", sessionID,
		"prompt_len", len(prompt),
		"active_total", len(activeSkills),
		"loaded_total", len(after),
		"loaded_this_turn", loadedThisTurn,
	)
}

// logDiscoveryStats emits a single structured log line summarising skill
// discovery for the current session. It is intentionally low-volume: one
// line per session start.
func logDiscoveryStats(
	builtin []*skills.Skill,
	builtinStates, userStates []*skills.SkillState,
	userPaths []string,
	allSkills, activeSkills []*skills.Skill,
	disabled []string,
) {
	countErrors := func(states []*skills.SkillState) int {
		n := 0
		for _, s := range states {
			if s.State == skills.StateError {
				n++
			}
		}
		return n
	}

	userOK := 0
	for _, s := range userStates {
		if s.State == skills.StateNormal {
			userOK++
		}
	}

	activeNames := make([]string, 0, len(activeSkills))
	for _, s := range activeSkills {
		activeNames = append(activeNames, s.Name)
	}

	xml := skills.ToPromptXML(activeSkills)

	slog.Info(
		"Skill discovery complete",
		"component", "skills",
		"builtin_ok", len(builtin),
		"builtin_errors", countErrors(builtinStates),
		"user_ok", userOK,
		"user_errors", countErrors(userStates),
		"user_paths", len(userPaths),
		"deduped_total", len(allSkills),
		"active", len(activeSkills),
		"disabled", len(disabled),
		"prompt_bytes", len(xml),
		"prompt_tok_est", skills.ApproxTokenCount(xml),
		"active_names", activeNames,
	)
}

func (c *coordinator) WaitBackgroundJobs() {
	if waiter, ok := c.getOrchestrator().(interface{ WaitBackgroundJobs() }); ok {
		waiter.WaitBackgroundJobs()
	}
}

type modelSelectionKey struct{}

type modelSelection struct {
	large config.SelectedModel
	small config.SelectedModel
}
