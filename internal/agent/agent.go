// Package agent is the core orchestration layer for Anvil AI agents.
//
// It provides session-based AI agent functionality for managing
// conversations, tool execution, and message handling. It coordinates
// interactions between language models, messages, sessions, and tools while
// handling features like automatic summarization, queuing, and token
// management.
package agent

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/bedrock"
	"charm.land/fantasy/providers/openrouter"
	"charm.land/fantasy/providers/vercel"
	"github.com/Broderick-Westrope/anvil/internal/agent/cacheusage"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/secrets"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/stringext"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/google/uuid"
)

const (
	DefaultSessionName = "Untitled Session"

	// Constants for auto-summarization thresholds.
	largeContextWindowThreshold = 200_000
	largeContextWindowBuffer    = 20_000
	smallContextWindowRatio     = 0.2
)

var userAgent = fmt.Sprintf("Anvil/%s", version.Version)

//go:embed templates/title.md
var titlePrompt []byte

//go:embed templates/summary.md
var summaryPrompt []byte

// Used to remove <think> tags from generated titles.
var (
	thinkTagRegex       = regexp.MustCompile(`(?s)<think>.*?</think>`)
	orphanThinkTagRegex = regexp.MustCompile(`</?think>`)
)

type SessionAgentCall struct {
	// retrySummary refreshes credentials after a summary failed with err,
	// sent with the OAuth access token rejected, and returns nil when the
	// summary should be tried again.
	retrySummary     func(ctx context.Context, rejected string, err error) error
	state            *runState
	SessionID        string
	Prompt           string
	ProviderOptions  fantasy.ProviderOptions
	Attachments      []message.Attachment
	MaxOutputTokens  int64
	Temperature      *float64
	TopP             *float64
	TopK             *int64
	FrequencyPenalty *float64
	PresencePenalty  *float64
	NonInteractive   bool
	// Await makes the caller wait for this call's own result, with its
	// context governing the run even after it queues or continues past
	// auto-compaction.
	Await bool

	// wake marks a run started by RunWake: it begins with a job notice
	// instead of a user prompt.
	wake bool
	// harnessPrompt marks a run whose prompt the harness wrote, such as a
	// compaction continuation's, so it isn't the user's input.
	harnessPrompt bool
	// wakeBudget is the count a wake used up, so one that delivers nothing
	// can give it back: wakeCounts, exemptWakes for a finished child
	// result, or nil for a free wake, which uses none.
	wakeBudget *csync.Map[string, int]
	// resume, when set, gets the outcome of a run its caller doesn't wait
	// for, a wake or a compaction continuation, while the run still owns
	// the session, so it can resume one that failed transiently. Nothing
	// else would: a wake has already delivered its notices, and a
	// continuation's caller has returned.
	resume func(ctx context.Context, call SessionAgentCall, result *fantasy.AgentResult, err error) (*fantasy.AgentResult, error)

	// Injections, when set, start the run instead of a user prompt: they
	// are persisted as one subagent_injection message, and Prompt becomes
	// their rendered text.
	Injections []message.InjectionContent
	// steering, when set, supplies human steers to deliver at each step
	// boundary of a subagent run.
	steering  *subagentLease
	restarted *restart.Marker
	// asked follows what started the run, for the leads it starts: set
	// only on a run the user's input or a wake started, nil otherwise. A
	// continuation carries it, so it still names the run's start.
	asked *askedRun

	// OnAuthRefresh, when non-nil, is called by fantasy when a stream
	// fails with an authentication error (HTTP 401). rejected is the
	// OAuth access token the failed attempt sent. The callback should
	// refresh credentials and return nil on success, in which case
	// fantasy retries the stream transparently. Returning an error
	// surfaces the original auth error without retry.
	OnAuthRefresh func(ctx context.Context, rejected string, err *fantasy.ProviderError) error
}

type SessionAgent interface {
	Run(context.Context, SessionAgentCall) (*fantasy.AgentResult, error)
	SetModels(large Model, small Model)
	SetProviderConfig(cfg config.ProviderConfig)
	SetTools(tools []fantasy.AgentTool)
	SetMCPListing(listing mcpListing)
	SetSystemPrompt(systemPrompt string)
	Cancel(sessionID string)
	CancelAll()
	IsSessionBusy(sessionID string) bool
	IsBusy() bool
	Summarize(context.Context, string, fantasy.ProviderOptions) error
	// RunWake starts a run for an idle session to deliver pending job
	// events, using call's options with no user prompt. eligible is
	// re-checked under the dispatch lock. It returns ErrSessionBusy,
	// ErrWakeNotAllowed, or nil without running when nothing is pending.
	RunWake(ctx context.Context, call SessionAgentCall, eligible func() bool) (*fantasy.AgentResult, error)
	// WakeAllowed reports whether RunWake's caps would let a wake of
	// sessionID for deliverable notices through, claiming nothing.
	WakeAllowed(sessionID string, deliverable jobevents.Deliverable) bool
	IsSummarizing(sessionID string) bool
	Model() Model
	// RequestOverhead is the size, in characters, of what every request
	// this agent sends carries besides the conversation: its system
	// prompt, with the MCP instructions a run adds, and the schemas of the
	// tools its model sees.
	RequestOverhead() int
}

type Model struct {
	Model      fantasy.LanguageModel
	CatwalkCfg catwalk.Model
	ModelCfg   config.SelectedModel
	FlatRate   bool
	// authToken is the OAuth access token the model's provider sends on
	// every request, or "" without an OAuth login. A 401 names it as the
	// rejected token, and a model whose authToken isn't the live one is
	// rebuilt before its next call.
	authToken string
}

func (m Model) outputLimit() int64 {
	return cmp.Or(m.ModelCfg.MaxTokens, m.CatwalkCfg.DefaultMaxTokens)
}

type sessionAgent struct {
	largeModel         *csync.Value[Model]
	smallModel         *csync.Value[Model]
	systemPromptPrefix *csync.Value[string]
	systemPrompt       *csync.Value[string]
	tools              *csync.Slice[fantasy.AgentTool]
	mcpListing         *csync.Value[mcpListing]
	// runningSteps holds the assistant message IDs of steps in flight.
	// The coordinator shares one set between all its agents.
	runningSteps *stepSet

	depth                int
	isSubAgent           bool
	sessions             session.Service
	messages             message.Service
	disableAutoSummarize bool
	isYolo               bool
	checkDiagrams        bool
	secrets              *secrets.Detector
	notify               pubsub.Publisher[notify.Notification]
	providerConfig       *csync.Value[config.ProviderConfig]
	jobEvents            *jobevents.Store
	// shellWakes reports whether shell job events may wake the session;
	// nil means they may.
	shellWakes func() bool
	// backgroundTasks lists a session's running background task calls;
	// nil means it has none.
	backgroundTasks func(sessionID string) []BackgroundTask
	// startedOn names the command a lead was started on, for its
	// compaction summary; nil for agents that aren't leads.
	startedOn func(ctx context.Context, sessionID string) string
	// onQuestionsChanged hears the lead questions the agent changed, and
	// onQuestionsRead the answers and dismissals its session read; nil
	// means nobody listens.
	onQuestionsChanged func(ctx context.Context, ids []int64)
	onQuestionsRead    func(ctx context.Context, delivered []questionDelivery)

	admission *admission
	onIdle    func(sessionID string)
	restarts  *restarts

	// usageRecorder receives one row per model response; nil disables
	// recording. agentName and workingDir are copied onto each row.
	usageRecorder *cacheusage.Recorder
	agentName     string
	workingDir    string
	// lastTurn holds each session's most recent turn-step history
	// fingerprint, so a run's first step can be compared with the previous
	// run. It lives in memory only. Subagent sessions are created per tool
	// call and run once, so their entries are deleted when the run ends.
	// Top-level entries stay for the life of the process; they are small
	// and bounded by the sessions used in it.
	lastTurn *csync.Map[string, turnPrefix]
	// lastCacheWrite is when the chief's last turn in this process wrote or
	// read its prompt cache, and the prefix it sent.
	lastCacheWrite *csync.Map[string, cacheWrite]

	// dispatchLocks serialise, per session, the decisions that start,
	// queue, or finish a run, so concurrent prompts, wakes, and
	// summaries never start two runs at once or lose a queued prompt.
	// They are never held across model calls.
	dispatchLocksMu sync.Mutex
	dispatchLocks   map[string]*dispatchLock
	summarizing     *csync.Map[string, *submissionOwner]
	// wakeCounts counts consecutive wake runs since the last user run or
	// completed child result, and wakeSuppressed marks sessions canceled
	// since the last user run.
	wakeCounts *csync.Map[string, int]
	// exemptWakes counts the session's wakes for finished background
	// results that used up a wake since the last user run, completed
	// result or first cancel.
	exemptWakes    *csync.Map[string, int]
	wakeSuppressed *csync.Map[string, bool]
	// leadWakeBudget marks the chief, whose wakes are budgeted per lead;
	// leadWakes counts each lead's wakes of a session since its last user
	// run.
	leadWakeBudget bool
	leadWakes      *csync.Map[string, map[string]leadWakeCount]
	hourCache      *hourCache
	chiefSummary   bool
	now            func() time.Time

	// backgroundJobs tracks fire-and-forget goroutines spawned by Run
	// (currently only title generation) so tests — and shutdown paths —
	// can wait for them instead of racing test/recorder teardown.
	backgroundJobs sync.WaitGroup
}

// dispatchLock is a session's dispatch mutex; refs, guarded by
// sessionAgent.dispatchLocksMu, counts its holders and waiters.
type dispatchLock struct {
	mu   sync.Mutex
	refs int
}

// WaitBackgroundJobs blocks until all fire-and-forget goroutines spawned
// by Run (e.g. title generation) have finished. Primarily for tests: the
// async title request must complete before a VCR recorder closes or the
// interaction is lost / logged after test completion.
func (a *sessionAgent) WaitBackgroundJobs() {
	a.backgroundJobs.Wait()
}

type SessionAgentOptions struct {
	admission            *admission
	restarts             *restarts
	runningSteps         *stepSet
	hourCache            *hourCache
	ChiefSummary         bool
	LargeModel           Model
	SmallModel           Model
	SystemPromptPrefix   string
	SystemPrompt         string
	Depth                int
	IsSubAgent           bool
	DisableAutoSummarize bool
	IsYolo               bool
	Sessions             session.Service
	Messages             message.Service
	Tools                []fantasy.AgentTool
	Notify               pubsub.Publisher[notify.Notification]
	ProviderConfig       config.ProviderConfig
	// JobEvents delivers background job notifications; nil disables them.
	JobEvents *jobevents.Store
	// OnIdle, when non-nil, is called after a run or summary finishes
	// with nothing queued for the session. It must not block.
	OnIdle func(sessionID string)
	// LeadWakeBudget budgets the session's wakes per lead, as the chief's
	// are, instead of by the job wake caps alone.
	LeadWakeBudget bool
	// ShellWakes reports whether shell job events may wake an idle
	// session; nil means they may. Finished child results wake it either
	// way.
	ShellWakes func() bool
	// BackgroundTasks lists a session's running background task calls,
	// for its compaction summary; nil means it has none.
	BackgroundTasks func(sessionID string) []BackgroundTask
	// StartedOn returns the line naming the command a lead was started
	// on, or "" when it was started on a brief, for its compaction summary;
	// nil for agents that aren't leads.
	StartedOn func(ctx context.Context, sessionID string) string
	// OnQuestionsChanged hears the lead questions the agent changed: one
	// delivered or whose wake was held. OnQuestionsRead hears the answers
	// and dismissals a persisted message delivered. Nil means nobody
	// listens.
	OnQuestionsChanged func(ctx context.Context, ids []int64)
	OnQuestionsRead    func(ctx context.Context, delivered []questionDelivery)
	// UsageRecorder records per-response cache usage; nil disables it.
	UsageRecorder *cacheusage.Recorder
	// AgentName and WorkingDir label recorded usage rows.
	AgentName  string
	WorkingDir string
	// CheckDiagrams asks the model to fix diagrams in its interactive
	// replies that don't render.
	CheckDiagrams bool
	// Secrets refuses tool calls that would write a masked secret's
	// placeholder; nil when masking is off.
	Secrets *secrets.Detector
}

func NewSessionAgent(
	opts SessionAgentOptions,
) SessionAgent {
	if opts.admission == nil {
		opts.admission = newAdmission(context.Background())
	}
	if opts.runningSteps == nil {
		opts.runningSteps = newStepSet()
	}
	return &sessionAgent{
		runningSteps:         opts.runningSteps,
		largeModel:           csync.NewValue(opts.LargeModel),
		smallModel:           csync.NewValue(opts.SmallModel),
		systemPromptPrefix:   csync.NewValue(opts.SystemPromptPrefix),
		systemPrompt:         csync.NewValue(opts.SystemPrompt),
		depth:                opts.Depth,
		isSubAgent:           opts.IsSubAgent,
		sessions:             opts.Sessions,
		messages:             opts.Messages,
		disableAutoSummarize: opts.DisableAutoSummarize,
		tools:                csync.NewSliceFrom(opts.Tools),
		mcpListing:           csync.NewValue(mcpListing{}),
		isYolo:               opts.IsYolo,
		checkDiagrams:        opts.CheckDiagrams,
		notify:               opts.Notify,
		providerConfig:       csync.NewValue(opts.ProviderConfig),
		admission:            opts.admission,
		restarts:             opts.restarts,
		jobEvents:            opts.JobEvents,
		onIdle:               opts.OnIdle,
		shellWakes:           opts.ShellWakes,
		backgroundTasks:      opts.BackgroundTasks,
		startedOn:            opts.StartedOn,
		onQuestionsChanged:   opts.OnQuestionsChanged,
		onQuestionsRead:      opts.OnQuestionsRead,
		usageRecorder:        opts.UsageRecorder,
		secrets:              opts.Secrets,
		agentName:            opts.AgentName,
		workingDir:           opts.WorkingDir,
		lastTurn:             csync.NewMap[string, turnPrefix](),
		lastCacheWrite:       csync.NewMap[string, cacheWrite](),
		dispatchLocks:        make(map[string]*dispatchLock),
		summarizing:          csync.NewMap[string, *submissionOwner](),
		wakeCounts:           csync.NewMap[string, int](),
		exemptWakes:          csync.NewMap[string, int](),
		wakeSuppressed:       csync.NewMap[string, bool](),
		leadWakeBudget:       opts.LeadWakeBudget,
		hourCache:            opts.hourCache,
		chiefSummary:         opts.ChiefSummary,
		now:                  time.Now,
		leadWakes:            csync.NewMap[string, map[string]leadWakeCount](),
	}
}

func (a *sessionAgent) Run(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
	if len(call.Injections) > 0 {
		call.Prompt = message.RenderInjections(call.Injections)
	}
	if call.Prompt == "" && !message.ContainsTextAttachment(call.Attachments) {
		return nil, ErrEmptyPrompt
	}
	if call.SessionID == "" {
		return nil, ErrSessionMissing
	}

	call.Attachments = fitAttachments(call.Attachments)
	if call.state == nil {
		call.state = &runState{}
	}
	job := submission{prompt: call.Prompt, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
		return a.runOwned(ctx, call)
	}}
	if call.Await {
		return a.admission.submitAwait(ctx, call.SessionID, job)
	}
	return a.admission.submit(ctx, call.SessionID, job)
}

func (a *sessionAgent) runOwned(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := call.state
	if err := a.beginAttempt(ctx, call); err != nil {
		return nil, err
	}
	// A lead's or specialist's run starts inside its parent's task call, so
	// this replaces the parent's tracker in its context with nil, as only
	// the user's submissions and wakes carry one.
	ctx = withAskedRun(ctx, call.asked)
	// Copy mutable fields under lock to avoid races with SetTools/SetModels.
	agentTools := a.tools.Copy()
	t := &turn{
		a:            a,
		call:         call,
		largeModel:   a.largeModel.Get(),
		providerCfg:  a.providerConfig.Get(),
		promptPrefix: a.systemPromptPrefix.Get(),
		mcpListing:   a.mcpListing.Get(),
		injected:     newInjectedMessages(),
		runID:        uuid.NewString(),
		sanitized:    make(map[string]bool),
	}

	currentSession, err := a.sessions.Get(ctx, call.SessionID)
	if err != nil {
		return a.abortSetup(ctx, fmt.Errorf("failed to get session: %w", err))
	}
	if state.acceptedUserID != "" {
		currentSession.LeafMessageID = state.acceptedUserID
	}
	t.session = currentSession
	t.leaf = currentSession.LeafMessageID
	t.parentSessionID = currentSession.ParentSessionID
	t.cacheTTL = a.cacheTTL(t.largeModel, t.parentSessionID)
	t.largeModel = pricedForCacheTTL(t.largeModel, t.cacheTTL)

	msgs, raw, err := a.getSessionMessages(ctx, currentSession)
	if err != nil {
		return a.abortSetup(ctx, fmt.Errorf("failed to get session messages: %w", err))
	}
	t.path = state.missedResultsPath(raw)

	agent := t.newAgent(agentTools, a.systemPrompt.Get())

	// Capture before any messages are added so we can auto-regenerate the
	// title after the first assistant response completes.
	if state.acceptedUserID == "" {
		state.firstMessage = len(msgs) == 0
	}
	isFirstMessage := state.firstMessage
	msgs, started, err := t.start(ctx, msgs)
	if err != nil {
		return a.abortSetup(ctx, err)
	}
	if !started {
		return nil, nil
	}

	// Add the session to the context. Subagents run on their parent's tool
	// context, so an inherited root session ID wins over this session's own.
	rootSessionID := cmp.Or(tools.GetRootSessionFromContext(ctx), call.SessionID)
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, call.SessionID)
	ctx = context.WithValue(ctx, tools.RootSessionIDContextKey, rootSessionID)
	t.genCtx = ctx
	t.persistCtx = context.WithoutCancel(ctx)

	// Drain any debounced message updates before returning. message.Service
	// already flushes synchronously on terminal updates, but a defer here
	// guarantees the contract at every Run exit (success, error, panic
	// recovery upstream) without callers needing to know.
	defer func() {
		if flushErr := a.messages.FlushAll(t.persistCtx); flushErr != nil {
			slog.Error("Failed to flush pending message updates after run", "error", flushErr)
		}
	}()

	history := fitHistory(a.preparePrompt(msgs, t.largeModel.CatwalkCfg.SupportsImages))
	files := attachmentFiles(call.Attachments)

	// prevTurn is the history of the session's last recorded turn step
	// before this run; the turn updates it after each step.
	if a.usageRecorder != nil {
		t.prevTurn, t.havePrevTurn = a.lastTurn.Get(call.SessionID)
		if t.parentSessionID != "" {
			defer a.lastTurn.Del(call.SessionID)
		}
	}
	// Deferred so that no exit, including a panic recovered upstream,
	// leaves the last step looking in flight and its calls timing forever.
	defer t.endStep()
	result, err := agent.Stream(ctx, t.streamCall(history, files))
	err = t.withLoginFailure(err)
	if err == nil {
		// Fantasy ignores OnStepFinish's error, so a failed step save
		// surfaces here.
		err = t.persistFailure()
	}
	if err != nil {
		recordErr := t.recordFailure(err)
		t.chargeUnfinishedStep()
		if recordErr != nil {
			return nil, localPersistence(t.persistCtx, recordErr)
		}
	}
	if err == nil && t.shouldSummarize {
		err = a.summarizeAndResume(ctx, call, len(t.assistant.ToolCalls()) > 0)
	}
	if t.stoppedForRestart || (err != nil && restartCancelled(ctx)) {
		return nil, a.stopForRestart(ctx, t)
	}
	if err != nil {
		return result, err
	}

	// Retitle after the first reply, except in non-interactive (task)
	// sub-sessions.
	if isFirstMessage && !call.NonInteractive {
		a.retitleFromFirstReply(ctx, call.SessionID, t.currentLeaf())
	}

	// Notify when the turn finishes, except in nested and non-interactive
	// sessions.
	if !call.NonInteractive && a.notify != nil {
		if err := a.notifyWhenFinished(ctx, call.SessionID, t.sessionTitle); err != nil {
			return nil, err
		}
	}

	a.reportIdleWhenDone(ctx, call.SessionID)
	if fix, ok := a.diagramFix(ctx, t); ok {
		a.runDiagramFix(ctx, t, fix)
	}
	return result, err
}

// notifyWhenFinished publishes an agent-finished notification once the
// session's submission completes, so the title is read after any rename.
func (a *sessionAgent) notifyWhenFinished(ctx context.Context, sessionID string, title func() string) error {
	owner, ok := ctx.Value(ownerKey{}).(*submissionOwner)
	if !ok || owner == nil || owner.sessionID != sessionID {
		return fmt.Errorf("missing submission owner for session %q", sessionID)
	}
	owner.onFinish = func() {
		a.notify.Publish(pubsub.CreatedEvent, notify.Notification{
			SessionID: sessionID, SessionTitle: title(), Type: notify.TypeAgentFinished,
		})
	}
	return nil
}

// summarizeAndResume compacts the session after a turn stopped because the
// context window was nearly full. If the turn was cut off mid tool use, it
// queues a new run that picks up from the summary.
func (a *sessionAgent) summarizeAndResume(ctx context.Context, call SessionAgentCall, interrupted bool) error {
	sent := a.largeModel.Get().authToken
	err := a.Summarize(ctx, call.SessionID, call.ProviderOptions)
	if err != nil && call.retrySummary != nil {
		if refreshErr := call.retrySummary(ctx, sent, err); refreshErr == nil {
			err = a.Summarize(ctx, call.SessionID, call.ProviderOptions)
		}
	}
	if err != nil {
		call.state.summaryFailed = true
		return err
	}
	if !interrupted {
		return nil
	}
	a.admission.continueWith(ctx, call.SessionID, a.continuation(continuationOf(call)))
	return nil
}

// continuationOf returns the call that continues call's compacted turn
// from the summary. It is the user's input only if call was.
func continuationOf(call SessionAgentCall) SessionAgentCall {
	call.harnessPrompt = !userTurn(call)
	// The injections were persisted by the interrupted turn; the
	// continuation starts from its own prompt.
	call.Injections = nil
	if call.wake {
		call.wake = false
		call.Prompt = "The previous session was interrupted because it got too long while handling background job updates. Continue from the summary."
	} else {
		call.Prompt = fmt.Sprintf("The previous session was interrupted because it got too long, the initial user request was: `%s`", call.Prompt)
	}
	call.state = &runState{}
	return call
}

// continuation returns the work that continues a compacted turn with call.
func (a *sessionAgent) continuation(call SessionAgentCall) submission {
	return submission{prompt: call.Prompt, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
		result, err := a.Run(ctx, call)
		if call.resume != nil {
			return call.resume(ctx, call, result, err)
		}
		return result, err
	}}
}

// retitleFromFirstReply regenerates the session title in the background
// from the branch ending at leaf, unless the user set the title. The
// assistant reply is already persisted, so the branch is loaded fresh.
func (a *sessionAgent) retitleFromFirstReply(ctx context.Context, sessionID, leaf string) {
	sess, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		slog.Error("Failed to load session for title regeneration", "error", err)
		return
	}
	if sess.TitleIsCustom {
		return
	}
	msgs, err := a.messages.GetBranchPath(ctx, leaf)
	if err != nil {
		slog.Error("Failed to load messages for title regeneration", "error", err)
		return
	}
	a.backgroundJobs.Add(1)
	go func() {
		defer a.backgroundJobs.Done()
		a.generateTitle(context.WithoutCancel(ctx), sessionID, msgs)
	}()
}

// RunWake implements SessionAgent.
func (a *sessionAgent) RunWake(ctx context.Context, call SessionAgentCall, eligible func() bool) (*fantasy.AgentResult, error) {
	if call.SessionID == "" {
		return nil, ErrSessionMissing
	}
	unlock := a.lockDispatch(call.SessionID)
	// Only results the current branch may receive count: a wake for one
	// held for another branch would deliver nothing.
	var deliverable jobevents.Deliverable
	if a.jobEvents != nil {
		var err error
		deliverable, err = a.noticeRouter().deliverableAt(ctx, call.SessionID)
		if err != nil {
			unlock()
			return nil, err
		}
	}
	plan := a.planWake(call.SessionID, deliverable)
	owner, err := a.admission.claimIdle(ctx, call.SessionID, func() error {
		if eligible != nil && !eligible() {
			return ErrWakeNotAllowed
		}
		return a.admitWake(call.SessionID, plan)
	})
	if err != nil {
		unlock()
		// The waker records a draft's holds itself (HoldWake), so only
		// admission's refusals are recorded here.
		var refusal wakeRefusal
		if errors.As(err, &refusal) {
			a.holdQuestionWakes(ctx, call.SessionID, refusal.reason)
		}
		return nil, err
	}
	switch {
	case plan.free:
	case plan.exempt:
		call.wakeBudget = a.exemptWakes
	default:
		call.wakeBudget = a.wakeCounts
	}
	if call.wakeBudget != nil {
		n, _ := call.wakeBudget.Get(call.SessionID)
		call.wakeBudget.Set(call.SessionID, n+1)
	}
	unlock()

	call.wake = true
	call.Prompt = ""
	call.Attachments = nil
	call.state = &runState{}
	call.asked = &askedRun{}
	return a.admission.execute(owner, submission{wake: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
		result, err := a.runOwned(ctx, call)
		if call.resume != nil {
			return call.resume(ctx, call, result, err)
		}
		return result, err
	}})
}

// wakePlan is how a wake of a session gets past its caps, decided under
// the dispatch lock.
type wakePlan struct {
	suppressed, free, exempt, spent, childResult bool
}

// planWake decides how a wake of sessionID gets past its caps. The caller
// holds the dispatch lock.
//
// A finished child result the parent asked for is neither chatter the cap
// guards against nor work a cancel should stop. A completed one wakes the
// parent every time until a cancel, as a foreground turn would keep
// calling task, brings any shell events along, and refills both budgets.
// A failed one, or any after a cancel, gets maxExemptWakes and then the
// ordinary rules: loop detection doesn't span wakes, so a run of failures
// must stop, and Esc must stop a parent that keeps starting children from
// its wakes.
func (a *sessionAgent) planWake(sessionID string, deliverable jobevents.Deliverable) wakePlan {
	var p wakePlan
	p.suppressed, _ = a.wakeSuppressed.Get(sessionID)
	p.free = !p.suppressed && a.jobEvents != nil && a.jobEvents.HasFreeWakingResult(sessionID, deliverable)
	exemptCount, _ := a.exemptWakes.Get(sessionID)
	p.childResult = a.jobEvents != nil && a.jobEvents.HasWakingResult(sessionID, deliverable)
	p.exempt = p.childResult && exemptCount < maxExemptWakes
	if a.leadWakeBudget {
		// The chief's lead budgets replace free wakes, and only user input
		// refills them. A question means its lead is blocked, so it wakes
		// the chief past the result budgets and uses none of them; past
		// their budgets, leads' notices wait for the user.
		question, result := a.leadWakesLeft(sessionID, deliverable)
		p.free = question
		p.exempt = result && exemptCount < maxChiefWakes
		p.spent = p.childResult && !p.free && !p.exempt
		p.childResult = false
	}
	return p
}

// admitWake returns ErrWakeNotAllowed when plan's wake of sessionID is
// past its caps. The caller holds the admission lock.
func (a *sessionAgent) admitWake(sessionID string, plan wakePlan) error {
	if a.wakeAllowedLocked(sessionID, plan) {
		return nil
	}
	switch {
	case a.leadWakeBudget && a.admission.pausedLocked(sessionID):
		return wakeRefusal{session.WakeHeldPaused}
	case plan.spent:
		slog.Info("Wake refused with a lead's notice waiting", "session_id", sessionID, "cancelled", plan.suppressed)
	case plan.childResult:
		slog.Info("Wake refused with a background result waiting", "session_id", sessionID, "cancelled", plan.suppressed)
	}
	return wakeRefusal{session.WakeHeldBudget}
}

// wakeRefusal is ErrWakeNotAllowed from admitWake, with the reason a
// held question shows.
type wakeRefusal struct{ reason session.WakeHeldReason }

func (wakeRefusal) Error() string { return ErrWakeNotAllowed.Error() }
func (wakeRefusal) Unwrap() error { return ErrWakeNotAllowed }

func (a *sessionAgent) wakeAllowedLocked(sessionID string, plan wakePlan) bool {
	if a.leadWakeBudget && a.admission.pausedLocked(sessionID) {
		return false
	}
	if plan.free || plan.exempt {
		return true
	}
	if plan.spent {
		return false
	}
	return !plan.suppressed && a.wakeCount(sessionID) < maxConsecutiveWakes &&
		(plan.childResult || a.shellWakes == nil || a.shellWakes())
}

func (a *sessionAgent) wakeCount(sessionID string) int {
	n, _ := a.wakeCounts.Get(sessionID)
	return n
}

// refundWake returns a wake that delivered nothing to counts, the budget
// it came from, if any.
func (a *sessionAgent) refundWake(sessionID string, counts *csync.Map[string, int]) {
	if counts == nil {
		return
	}
	unlock := a.lockDispatch(sessionID)
	defer unlock()
	n, _ := counts.Get(sessionID)
	if n > 0 {
		counts.Set(sessionID, n-1)
	}
}

// lockDispatch locks the session's dispatch mutex and returns the
// function that unlocks it. Entries are reference-counted, holders and
// waiters alike, and removed when the last one unlocks, so the map only
// holds sessions with dispatch decisions in progress.
func (a *sessionAgent) lockDispatch(sessionID string) (unlock func()) {
	a.dispatchLocksMu.Lock()
	l, ok := a.dispatchLocks[sessionID]
	if !ok {
		l = &dispatchLock{}
		a.dispatchLocks[sessionID] = l
	}
	l.refs++
	a.dispatchLocksMu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		a.dispatchLocksMu.Lock()
		defer a.dispatchLocksMu.Unlock()
		if l.refs--; l.refs == 0 {
			delete(a.dispatchLocks, sessionID)
		}
	}
}

func (a *sessionAgent) abortSetup(ctx context.Context, err error) (*fantasy.AgentResult, error) {
	if owner, ok := ctx.Value(ownerKey{}).(*submissionOwner); ok && owner != nil {
		owner.handoffOnError = true
	}
	return nil, localPersistence(ctx, err)
}

// localPersistence marks err from a database write or read made with ctx
// as a failure of local persistence, so a task call doesn't retry it. A
// failure that only happened because ctx was cancelled, such as by an
// interrupt, isn't one.
func localPersistence(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return err
	}
	return persistenceError{err}
}

// persistenceError marks err as a failure of local persistence, without
// changing its message.
type persistenceError struct{ err error }

func (e persistenceError) Error() string        { return e.err.Error() }
func (e persistenceError) Unwrap() error        { return e.err }
func (e persistenceError) Is(target error) bool { return target == errLocalPersistence }

func (a *sessionAgent) reportIdleWhenDone(ctx context.Context, sessionID string) {
	if a.onIdle == nil {
		return
	}
	if owner, ok := ctx.Value(ownerKey{}).(*submissionOwner); ok && owner != nil && owner.sessionID == sessionID {
		owner.onIdle = func() { a.onIdle(sessionID) }
	}
}

func (a *sessionAgent) Summarize(ctx context.Context, sessionID string, opts fantasy.ProviderOptions) error {
	_, err := a.admission.submit(ctx, sessionID, submission{exclusive: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
		return nil, a.summarizeOwned(ctx, sessionID, opts)
	}})
	return err
}

// Anthropic wrote compaction summaries at about 70 output tokens a second,
// counting the wait for the first token.
const summaryOutputTokensPerSecond = 70

// summaryDrainSharePercent is how much of compactionCap, the time a restart
// drain gives a compaction, a summary may take, leaving room for a
// compaction that starts after the drain does.
const summaryDrainSharePercent = 75

const summaryMaxOutputTokens = int64(compactionCap/time.Second) * summaryOutputTokensPerSecond * summaryDrainSharePercent / 100

func (a *sessionAgent) summarizeOwned(ctx context.Context, sessionID string, opts fantasy.ProviderOptions) error {
	if owner, ok := ctx.Value(ownerKey{}).(*submissionOwner); ok && owner != nil {
		a.summarizing.Set(sessionID, owner)
		defer a.summarizing.CompareAndDelete(sessionID, owner)
		owner.compacting.Store(true)
		defer owner.compacting.Store(false)
	}
	currentSession, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return localPersistence(ctx, fmt.Errorf("failed to get session: %w", err))
	}
	// Copy mutable fields under lock to avoid races with SetModels.
	largeModel := a.largeModel.Get()
	call := a.newSideCall(usageKindSummary, sessionID, currentSession.ParentSessionID, largeModel)
	msgs, rawPath, err := a.getSessionMessages(ctx, currentSession)
	if err != nil {
		return localPersistence(ctx, err)
	}
	if len(msgs) == 0 {
		// Nothing to summarize.
		return nil
	}

	aiMsgs := fitHistory(a.preparePrompt(msgs, largeModel.CatwalkCfg.SupportsImages))

	genCtx := ctx
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	defer func() {
		if flushErr := a.messages.FlushAll(persistCtx); flushErr != nil {
			slog.Error("Failed to flush pending message updates after summarize", "error", flushErr)
		}
	}()

	cut := a.cutForCompaction(currentSession, msgs, rawPath)

	// Create a compaction message as a placeholder (MessageType =
	// compaction), parented to the current leaf.
	compactionMsg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:            message.Assistant,
		Model:           largeModel.Model.Model(),
		Provider:        largeModel.Model.Provider(),
		ParentMessageID: currentSession.LeafMessageID,
		MessageType:     message.MessageTypeCompaction,
	})
	if err != nil {
		return localPersistence(ctx, err)
	}

	call.messageID = compactionMsg.ID
	run := &summaryRun{a: a, sessionID: sessionID, genCtx: genCtx, persistCtx: persistCtx, msg: &compactionMsg}
	summarize := func(allowWarm bool) (*fantasy.AgentResult, error) {
		var agent fantasy.Agent
		var streamCall fantasy.AgentStreamCall
		if a.chiefSummary {
			agent, streamCall = a.chiefSummaryCall(call, currentSession, aiMsgs, largeModel, allowWarm)
		} else {
			agent = fantasy.NewAgent(largeModel.Model,
				fantasy.WithSystemPrompt(string(summaryPrompt)),
				fantasy.WithUserAgent(userAgent),
			)
			streamCall = call.streamCall(buildSummaryPrompt(currentSession.Todos))
			streamCall.Messages = aiMsgs
			streamCall.Headers = sessionHeaders(sessionID)
		}
		streamCall.ProviderOptions = opts
		// Some providers (e.g. LM Studio) reject a max of 0.
		if limit := min(largeModel.outputLimit(), summaryMaxOutputTokens); limit > 0 {
			streamCall.MaxOutputTokens = &limit
		}
		streamCall.OnReasoningDelta = run.onReasoningDelta
		streamCall.OnReasoningEnd = run.onReasoningEnd
		streamCall.OnTextDelta = run.onTextDelta
		return agent.Stream(genCtx, streamCall)
	}
	resp, err := summarize(true)
	var warmCost float64
	if err == nil && call.markers && len(resp.Response.Content.ToolCalls()) > 0 {
		warmCost = usageCost(call.model, resp.TotalUsage, a.openrouterRunCost(resp.Steps), false)
		compactionMsg.Parts = []message.ContentPart{}
		updateErr := a.messages.Update(genCtx, compactionMsg)
		if updateErr != nil {
			return run.recordFailure(updateErr)
		}
		resp, err = summarize(false)
	}
	if err != nil {
		return run.recordFailure(err)
	}
	if resp.Response.FinishReason == fantasy.FinishReasonLength {
		slog.Warn("Compaction summary stopped at its output limit, so it may be cut off", "session_id", sessionID)
	}
	if strings.TrimSpace(compactionMsg.Content().Text) == "" {
		return run.recordFailure(fmt.Errorf("%w (finish reason %s)", errEmptySummary, resp.Response.FinishReason))
	}
	if len(resp.Response.Content.ToolCalls()) > 0 {
		return run.recordFailure(fmt.Errorf("%w: it called a tool instead", errEmptySummary))
	}

	// Populate the CompactionContent part with the generated summary.
	summaryText := compactionMsg.Content().Text
	summaryText = appendBackgroundJobsSection(summaryText,
		shell.GetBackgroundShellManager().ListBySession(sessionID), time.Now())
	if a.backgroundTasks != nil {
		summaryText = appendBackgroundTasksSection(summaryText, a.backgroundTasks(sessionID), time.Now())
	}
	if a.chiefSummary {
		summaryText += todayAfterCompaction(currentSession.Todos)
	}
	if a.startedOn != nil {
		if line := a.startedOn(ctx, sessionID); line != "" {
			summaryText += "\n\n" + line
		}
	}
	compactionMsg.Parts = []message.ContentPart{
		message.CompactionContent{
			Summary:          summaryText,
			FirstKeptEntryID: cut.firstKeptEntryID,
			TokensBefore:     cut.tokensBefore,
			TokensAfter:      cut.keptTokens + message.EstimateMessageTokens(message.Message{Parts: []message.ContentPart{message.TextContent{Text: summaryText}}}),
		},
	}
	compactionMsg.AddFinish(message.FinishReasonEndTurn, "", "")
	// Use parent ctx (not genCtx) so the CompactionContent update
	// survives even if the user cancels between LLM completion and
	// this write. Without it the compaction never lands, and the
	// finished, billed summary is lost.
	err = a.messages.Update(persistCtx, compactionMsg)
	if err != nil {
		return localPersistence(persistCtx, err)
	}

	// Update session usage. The leaf already points to the compaction
	// message (advanced atomically by Create() above).
	usage := resp.Response.Usage
	currentSession.CompletionTokens = summaryCompletionTokens(usage, compactionMsg)
	currentSession.PromptTokens = 0
	currentSession.EstimatedUsage = usageIsZero(usage)
	// The summary is finished and billed, so it's recorded even if the
	// user cancels now.
	_, err = a.sessions.Save(persistCtx, currentSession)
	if err != nil {
		return localPersistence(persistCtx, err)
	}
	cost := warmCost + usageCost(call.model, resp.TotalUsage, a.openrouterRunCost(resp.Steps), false)
	err = a.sessions.AddCost(persistCtx, sessionID, cost)
	if err != nil {
		return localPersistence(persistCtx, err)
	}

	a.reportIdleWhenDone(ctx, sessionID)
	return nil
}

// anthropicCacheProviders are the provider types that take explicit
// Anthropic ephemeral cache markers.
var anthropicCacheProviders = []string{anthropic.Name, bedrock.Name, vercel.Name}

// usesAnthropicCacheMarkers reports whether providerType takes explicit
// Anthropic ephemeral cache markers.
func usesAnthropicCacheMarkers(providerType string) bool {
	return slices.Contains(anthropicCacheProviders, providerType)
}

// anthropicCacheDisabled reports whether ANVIL_DISABLE_ANTHROPIC_CACHE
// turns Anthropic cache markers off.
func anthropicCacheDisabled() bool {
	disabled, _ := strconv.ParseBool(os.Getenv("ANVIL_DISABLE_ANTHROPIC_CACHE"))
	return disabled
}

func (a *sessionAgent) getCacheControlOptions() fantasy.ProviderOptions {
	if anthropicCacheDisabled() {
		return fantasy.ProviderOptions{}
	}
	opts := make(fantasy.ProviderOptions, len(anthropicCacheProviders))
	for _, name := range anthropicCacheProviders {
		opts[name] = &anthropic.ProviderCacheControlOptions{
			CacheControl: anthropic.CacheControl{Type: "ephemeral"},
		}
	}
	return opts
}

// sessionHeaders returns the HTTP headers we use for cache affinity on
// every LLM request for a given session.
//
// The session hash is used instead of the raw UUID so the header
// value is deterministic and opaque.
func sessionHeaders(sessionID string) map[string]string {
	hash := session.HashID(sessionID)
	return map[string]string{
		"x-session-id":       hash,
		"x-session-affinity": hash,
	}
}

func (a *sessionAgent) createUserMessage(ctx context.Context, call SessionAgentCall, parentMessageID string) (message.Message, error) {
	if len(call.Injections) > 0 {
		msg, err := a.createInjectionMessage(ctx, call.SessionID, parentMessageID, call.Injections)
		if err != nil {
			return message.Message{}, fmt.Errorf("failed to create injection message: %w", err)
		}
		return msg, nil
	}
	parts := []message.ContentPart{message.TextContent{Text: call.Prompt}}
	var attachmentParts []message.ContentPart
	for _, attachment := range call.Attachments {
		attachmentParts = append(attachmentParts, message.BinaryContent{Path: attachment.FilePath, MIMEType: attachment.MimeType, Data: attachment.Content})
	}
	parts = append(parts, attachmentParts...)
	msg, err := a.messages.Create(ctx, call.SessionID, message.CreateMessageParams{
		Role:            message.User,
		Parts:           parts,
		ParentMessageID: parentMessageID,
	})
	if err != nil {
		return message.Message{}, fmt.Errorf("failed to create user message: %w", err)
	}
	return msg, nil
}

func (a *sessionAgent) preparePrompt(msgs []message.Message, supportsImages bool) []fantasy.Message {
	var history []fantasy.Message
	if !a.isSubAgent && !a.chiefSummary {
		history = append(history, fantasy.NewUserMessage(
			fmt.Sprintf("<system_reminder>%s</system_reminder>",
				`This is a reminder that your todo list is currently empty. DO NOT mention this to the user explicitly because they are already aware.
If you are working on tasks that would benefit from a todo list please use the "todos" tool to create one.
If not, please feel free to ignore. Again do not mention this message to the user.`,
			),
		))
	}
	// Tool results are emitted right after the assistant message that
	// requested them, not at their stored position; see toolResultIndex.
	results := newToolResultIndex(msgs)

	for _, m := range msgs {
		// Skip empty messages, and assistant messages without content or
		// tool calls (cancelled before they returned anything).
		if len(m.Parts) == 0 || (m.Role == message.Assistant && len(m.ToolCalls()) == 0 && m.Content().Text == "" && m.ReasoningContent().String() == "") {
			continue
		}
		switch m.Role {
		case message.Tool:
			// Tool results are emitted right after their assistant message.
		case message.Assistant:
			history = append(history, m.ToAIMessage()...)
			if len(m.ToolCalls()) > 0 {
				history = append(history, results.take(m))
			}
		default:
			history = append(history, m.ToAIMessage()...)
		}
	}

	if !supportsImages {
		for i := range history {
			if history[i].Role == fantasy.MessageRoleUser {
				history[i].Content = filterFileParts(history[i].Content)
			}
		}
	}
	return history
}

// attachmentFiles returns the binary attachments as file parts. Text
// attachments are sent in the prompt text instead.
func attachmentFiles(attachments []message.Attachment) []fantasy.FilePart {
	var files []fantasy.FilePart
	for _, attachment := range attachments {
		if attachment.IsText() {
			continue
		}
		files = append(files, fantasy.FilePart{
			Filename:  attachment.FileName,
			Data:      attachment.Content,
			MediaType: attachment.MimeType,
		})
	}
	return files
}

// filterFileParts removes fantasy.FilePart entries from a slice of message
// parts. Used to strip image attachments from historical user messages when
// the current model does not support them.
func filterFileParts(parts []fantasy.MessagePart) []fantasy.MessagePart {
	filtered := make([]fantasy.MessagePart, 0, len(parts))
	for _, part := range parts {
		if _, ok := fantasy.AsMessagePart[fantasy.FilePart](part); ok {
			continue
		}
		filtered = append(filtered, part)
	}
	return filtered
}

// toolResultIndex holds a transcript's tool results by the ID of the call
// they answer. Messages can be written to a session concurrently (e.g.
// resuming while a tool is still running), which interleaves user messages
// between a tool call and its result, or stores a result before its call.
// LLM APIs require every tool call to be followed by its results before any
// other message, and strict-adjacency providers (e.g. Kimi, DeepSeek)
// reject the request otherwise, permanently locking the session. So results
// are re-emitted next to the assistant message that requested them.
type toolResultIndex map[string][]fantasy.MessagePart

// newToolResultIndex indexes the tool results in msgs, dropping any result
// whose call is not in msgs: an orphaned result fails API validation on
// every later turn.
func newToolResultIndex(msgs []message.Message) toolResultIndex {
	knownCalls := make(map[string]struct{})
	var toolMsgs []fantasy.Message
	for _, m := range msgs {
		switch m.Role {
		case message.Assistant:
			for _, tc := range m.ToolCalls() {
				knownCalls[tc.ID] = struct{}{}
			}
		case message.Tool:
			toolMsgs = append(toolMsgs, m.ToAIMessage()...)
		}
	}
	index := make(toolResultIndex)
	for _, aiMsg := range toolMsgs {
		for _, part := range aiMsg.Content {
			tr, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
			_, known := knownCalls[tr.ToolCallID]
			switch {
			case !ok:
				// Tool-role ToAIMessage only emits ToolResultParts today;
				// log so unexpected parts do not vanish silently.
				slog.Warn(
					"Dropping unexpected non-tool-result part from tool message",
					"part_type", fmt.Sprintf("%T", part),
				)
			case !known:
				slog.Warn(
					"Dropping orphaned tool result with no matching tool call",
					"tool_call_id", tr.ToolCallID,
				)
			default:
				index[tr.ToolCallID] = append(index[tr.ToolCallID], part)
			}
		}
	}
	return index
}

// take builds the tool message that must immediately follow the assistant
// message m, removing its results from the index so a result stored in a
// message that also holds results for other assistants' calls is emitted
// exactly once. Tool calls without any stored result (e.g. an interrupted
// session) receive a synthetic error response so the conversation keeps
// working.
func (idx toolResultIndex) take(m message.Message) fantasy.Message {
	content := make([]fantasy.MessagePart, 0, len(m.ToolCalls()))
	for _, tc := range m.ToolCalls() {
		parts := idx[tc.ID]
		delete(idx, tc.ID)
		if len(parts) > 0 {
			content = append(content, parts...)
			continue
		}
		slog.Warn("Injecting synthetic tool result for orphaned tool call",
			"tool_call_id", tc.ID,
			"tool_name", tc.Name,
		)
		content = append(content, fantasy.ToolResultPart{
			ToolCallID: tc.ID,
			Output: fantasy.ToolResultOutputContentError{
				Error: errors.New("tool call was interrupted and did not produce a result, you may retry this call if the result is still needed"),
			},
		})
	}
	return fantasy.Message{
		Role:    fantasy.MessageRoleTool,
		Content: content,
	}
}

func (a *sessionAgent) getSessionMessages(ctx context.Context, sess session.Session) (filtered, raw []message.Message, err error) {
	if sess.LeafMessageID == "" {
		return nil, nil, nil
	}

	raw, err = a.messages.GetBranchPath(ctx, sess.LeafMessageID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get branch path: %w", err)
	}
	if len(raw) == 0 {
		return nil, nil, nil
	}

	return message.FilterBranchPathForContext(raw), raw, nil
}

// maxTitleConversationChars is the maximum number of characters from the
// conversation to include in the title generation prompt.
const maxTitleConversationChars = 4000

// formatConversationForTitle serializes messages as "role: content" lines,
// including only user and assistant text messages. The result is truncated
// to maxTitleConversationChars.
func formatConversationForTitle(msgs []message.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		if m.Role != message.User && m.Role != message.Assistant {
			continue
		}
		text := strings.TrimSpace(m.Content().Text)
		if text == "" {
			continue
		}
		fmt.Fprintf(&b, "%s: %s\n", m.Role, text)
		if b.Len() >= maxTitleConversationChars {
			break
		}
	}
	result := b.String()
	if len(result) > maxTitleConversationChars {
		// Truncate to rune boundary to avoid splitting multi-byte characters.
		runes := []rune(result)
		truncated := make([]rune, 0, len(runes))
		size := 0
		for _, r := range runes {
			size += utf8.RuneLen(r)
			if size > maxTitleConversationChars {
				break
			}
			truncated = append(truncated, r)
		}
		result = string(truncated)
	}
	return result
}

// completeSmallMaxTokens bounds a one-shot small-model reply from a model
// that doesn't reason.
const completeSmallMaxTokens = 1024

// completeSmall sends one prompt to the small model outside any session
// and returns its reply and the model's ID.
func (a *sessionAgent) completeSmall(ctx context.Context, system, prompt string) (string, string, error) {
	small := a.smallModel.Get()
	if small.Model == nil {
		return "", "", errors.New("small model not configured")
	}
	tok := int64(completeSmallMaxTokens)
	if small.CatwalkCfg.CanReason {
		tok = max(tok, small.CatwalkCfg.DefaultMaxTokens)
	}
	agent := fantasy.NewAgent(small.Model,
		fantasy.WithSystemPrompt(system),
		fantasy.WithMaxOutputTokens(tok),
		fantasy.WithUserAgent(userAgent),
	)
	call := a.newSideCall(usageKindSmall, "", "", small)
	call.agentName = bouncerReviewerAgentName
	resp, err := agent.Stream(ctx, call.streamCall(prompt))
	if err != nil {
		return "", small.ModelCfg.Model, fmt.Errorf("small model: %w", err)
	}
	return resp.Response.Content.Text(), small.ModelCfg.Model, nil
}

// generateTitle generates a session title from the full conversation
// context. Callers must pre-check TitleIsCustom before calling.
func (a *sessionAgent) generateTitle(ctx context.Context, sessionID string, msgs []message.Message) {
	conversationText := formatConversationForTitle(msgs)
	if conversationText == "" {
		return
	}

	// Ensure the session always gets a title even if every path below
	// fails or the context is cancelled before we finish.
	var titleSaved bool
	defer func() {
		if !titleSaved {
			fallbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := a.sessions.Rename(fallbackCtx, sessionID, DefaultSessionName, false); err != nil {
				slog.Error("Failed to save fallback session title", "error", err)
			}
		}
	}()

	smallModel := a.smallModel.Get()
	largeModel := a.largeModel.Get()
	// The fallback loop below sets the call's attempt and model before each
	// attempt so every attempt that reports usage is recorded against the
	// model that made it.
	call := a.newSideCall(usageKindTitle, sessionID, "", Model{})

	newAgent := func(m fantasy.LanguageModel, p []byte, tok int64) fantasy.Agent {
		return fantasy.NewAgent(m,
			fantasy.WithSystemPrompt(string(p)+"\n /no_think"),
			fantasy.WithMaxOutputTokens(tok),
			fantasy.WithUserAgent(userAgent),
		)
	}

	streamCall := call.streamCall(fmt.Sprintf("Label this conversation:\n\n%s\n <think>\n\n</think>", conversationText))

	type modelAttempt struct {
		name  string
		model Model
	}
	attempts := []modelAttempt{
		{"small", smallModel},
		{"large", largeModel},
	}

	var resp *fantasy.AgentResult
	var err error
	var model Model
	var success bool
	for i, attempt := range attempts {
		call.attempt, call.model = i, attempt.model
		tok := int64(40)
		if attempt.model.CatwalkCfg.CanReason {
			tok = attempt.model.CatwalkCfg.DefaultMaxTokens
		}
		agent := newAgent(attempt.model.Model, titlePrompt, tok)
		resp, err = agent.Stream(ctx, streamCall)
		if err == nil && resp.Response.FinishReason != fantasy.FinishReasonLength {
			model = attempt.model
			slog.Debug("Generated title with " + attempt.name + " model")
			success = true
			break
		}
		if err != nil {
			slog.Error("Error generating title with "+attempt.name+" model; trying next", "err", err)
		} else {
			slog.Error("Title generation hit token limit with " + attempt.name + " model; trying next")
		}
	}
	if !success {
		// The deferred fallback will save the default session name.
		return
	}

	// Clean up title.
	var title string
	title = strings.ReplaceAll(resp.Response.Content.Text(), "\n", " ")

	// Remove thinking tags if present.
	title = thinkTagRegex.ReplaceAllString(title, "")
	title = orphanThinkTagRegex.ReplaceAllString(title, "")

	title = strings.TrimSpace(title)
	title = cmp.Or(title, DefaultSessionName)

	// Calculate usage and cost.
	cost := usageCost(model, resp.TotalUsage, a.openrouterRunCost(resp.Steps), false)
	promptTokens := contextTokens(resp.TotalUsage)
	completionTokens := resp.TotalUsage.OutputTokens

	// Atomically update only title and usage fields to avoid overriding other
	// concurrent session updates.
	saveErr := a.sessions.UpdateTitleAndUsage(ctx, sessionID, title, false, promptTokens, completionTokens, cost)
	if saveErr != nil {
		slog.Error("Failed to save session title and usage", "error", saveErr)
		return
	}
	titleSaved = true
}

func (a *sessionAgent) openrouterCost(metadata fantasy.ProviderMetadata) *float64 {
	openrouterMetadata, ok := metadata[openrouter.Name]
	if !ok {
		return nil
	}

	opts, ok := openrouterMetadata.(*openrouter.ProviderMetadata)
	if !ok {
		return nil
	}
	return &opts.Usage.Cost
}

// openrouterRunCost sums the cost OpenRouter reported for each step of a
// run, or returns nil when it reported none.
func (a *sessionAgent) openrouterRunCost(steps []fantasy.StepResult) *float64 {
	var total *float64
	for _, step := range steps {
		if stepCost := a.openrouterCost(step.ProviderMetadata); stepCost != nil {
			sum := *stepCost
			if total != nil {
				sum += *total
			}
			total = &sum
		}
	}
	return total
}

// usageCost prices usage at the model's catwalk rates. An override cost
// (e.g. from OpenRouter) replaces the rates, and flat-rate models and
// estimated usage cost nothing.
func usageCost(model Model, usage fantasy.Usage, overrideCost *float64, estimated bool) float64 {
	if estimated || model.FlatRate {
		return 0
	}
	if overrideCost != nil {
		return *overrideCost
	}
	modelConfig := model.CatwalkCfg
	return modelConfig.CostPer1MInCached/1e6*float64(usage.CacheCreationTokens) +
		modelConfig.CostPer1MOutCached/1e6*float64(usage.CacheReadTokens) +
		modelConfig.CostPer1MIn/1e6*float64(usage.InputTokens) +
		modelConfig.CostPer1MOut/1e6*float64(usage.OutputTokens)
}

// updateSessionUsage applies usage to session in memory and returns the
// cost it added.
func (a *sessionAgent) updateSessionUsage(model Model, session *session.Session, usage fantasy.Usage, overrideCost *float64, estimated bool) float64 {
	if !usageIsZero(usage) {
		session.EstimatedUsage = estimated
	}
	cost := usageCost(model, usage, overrideCost, estimated)
	session.Cost += cost
	updateSessionTokenCounters(session, usage)
	return cost
}

// saveSessionUsage applies usage to sess and saves it. Cost is added
// separately, because Save never writes it.
func (a *sessionAgent) saveSessionUsage(ctx context.Context, model Model, sess *session.Session, usage fantasy.Usage, overrideCost *float64, estimated bool) error {
	cost := a.updateSessionUsage(model, sess, usage, overrideCost, estimated)
	if _, err := a.sessions.Save(ctx, *sess); err != nil {
		return err
	}
	return a.sessions.AddCost(ctx, sess.ID, cost)
}

// contextTokens returns the size of the prompt the provider processed for
// a step. Providers with prompt caching (Anthropic, Bedrock, Vercel) report
// the prompt as three disjoint buckets: tokens served from cache, tokens
// newly written to the cache, and the uncached remainder. All three occupy
// the context window, so all three count. Providers without cache writes
// leave CacheCreationTokens at zero, and the OpenAI-style providers already
// subtract cached tokens from InputTokens, so nothing is counted twice.
func contextTokens(usage fantasy.Usage) int64 {
	return usage.InputTokens + usage.CacheReadTokens + usage.CacheCreationTokens
}

func updateSessionTokenCounters(session *session.Session, usage fantasy.Usage) {
	if usage.OutputTokens != 0 {
		session.CompletionTokens = usage.OutputTokens
	}
	if promptTokens := contextTokens(usage); promptTokens != 0 {
		session.PromptTokens = promptTokens
	}
}

func summaryCompletionTokens(usage fantasy.Usage, summaryMessage message.Message) int64 {
	if usage.OutputTokens != 0 {
		return usage.OutputTokens
	}
	return approxTokenCount(summaryMessage.Content().Text) + approxTokenCount(summaryMessage.ReasoningContent().String())
}

func (a *sessionAgent) Cancel(sessionID string) {
	unlock := a.lockDispatch(sessionID)
	// The chief's session cap resets only on user input.
	if suppressed, _ := a.wakeSuppressed.Get(sessionID); !suppressed && !a.leadWakeBudget {
		a.exemptWakes.Del(sessionID)
	}
	a.wakeSuppressed.Set(sessionID, true)
	unlock()

	a.admission.cancel(sessionID)
}

func (a *sessionAgent) IsSummarizing(sessionID string) bool {
	_, summarizing := a.summarizing.Get(sessionID)
	return summarizing
}

func (a *sessionAgent) CancelAll() {
	a.admission.cancelAll()
}

func (a *sessionAgent) IsBusy() bool {
	return a.admission.busy("")
}

func (a *sessionAgent) IsSessionBusy(sessionID string) bool {
	return a.admission.busy(sessionID)
}

func (a *sessionAgent) SetModels(large Model, small Model) {
	a.largeModel.Set(large)
	a.smallModel.Set(small)
}

func (a *sessionAgent) SetProviderConfig(cfg config.ProviderConfig) {
	a.providerConfig.Set(cfg)
}

func (a *sessionAgent) SetTools(tools []fantasy.AgentTool) {
	a.tools.SetSlice(tools)
}

func (a *sessionAgent) SetMCPListing(listing mcpListing) {
	a.mcpListing.Set(listing)
}

func (a *sessionAgent) RequestOverhead() int {
	size := len(a.systemPromptPrefix.Get()) + len(a.systemPrompt.Get()) + len(mcpInstructions(a.mcpListing.Get()))
	for _, tool := range a.tools.Copy() {
		info := tool.Info()
		schema, err := json.Marshal(struct {
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Parameters  any      `json:"parameters"`
			Required    []string `json:"required"`
		}{info.Name, info.Description, info.Parameters, info.Required})
		if err != nil {
			// Unencodable parameters can't be sent either; count what is
			// known.
			size += len(info.Name) + len(info.Description)
			continue
		}
		size += len(schema)
	}
	return size
}

func (a *sessionAgent) SetSystemPrompt(systemPrompt string) {
	a.systemPrompt.Set(systemPrompt)
}

func (a *sessionAgent) Model() Model {
	return a.largeModel.Get()
}

// convertToToolResult converts a fantasy tool result to a message tool result.
func (a *sessionAgent) convertToToolResult(result fantasy.ToolResultContent) message.ToolResult {
	baseResult := message.ToolResult{
		ToolCallID: result.ToolCallID,
		Name:       result.ToolName,
		Metadata:   result.ClientMetadata,
	}

	switch result.Result.GetType() {
	case fantasy.ToolResultContentTypeText:
		if r, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](result.Result); ok {
			baseResult.Content = r.Text
		}
	case fantasy.ToolResultContentTypeError:
		if r, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](result.Result); ok {
			baseResult.Content = r.Error.Error()
			baseResult.IsError = true
		}
	case fantasy.ToolResultContentTypeMedia:
		if r, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](result.Result); ok {
			if !stringext.IsValidBase64(r.Data) {
				slog.Warn("Tool returned media with invalid base64 data, discarding image",
					"tool", result.ToolName,
					"tool_call_id", result.ToolCallID,
				)
				baseResult.Content = "Tool returned image data with invalid encoding"
				baseResult.IsError = true
			} else {
				content := r.Text
				if content == "" {
					content = message.MediaPlaceholder(r.MediaType)
				}
				baseResult.Content = content
				baseResult.Data = r.Data
				baseResult.MIMEType = r.MediaType
			}
		}
	}

	return baseResult
}

// workaroundProviderMediaLimitations converts media content in tool results to
// user messages for providers that don't natively support images in tool results.
//
// Problem: OpenAI, Google, OpenRouter, and other OpenAI-compatible providers
// don't support sending images/media in tool result messages - they only accept
// text in tool results. However, they DO support images in user messages.
//
// If we send media in tool results to these providers, the API returns an error.
//
// Solution: For these providers, we:
//  1. Replace the media in the tool result with a text placeholder
//  2. Inject a user message immediately after with the image as a file attachment
//  3. This maintains the tool execution flow while working around API limitations
//
// Anthropic and Bedrock support images natively in tool results, so we skip
// this workaround for them.
//
// Example transformation:
//
//	BEFORE: [tool result: image data]
//	AFTER:  [tool result: "Image loaded - see attached"], [user: image attachment]
func (a *sessionAgent) workaroundProviderMediaLimitations(messages []fantasy.Message, largeModel Model) []fantasy.Message {
	providerSupportsMedia := largeModel.ModelCfg.Provider == string(catwalk.InferenceProviderAnthropic) ||
		largeModel.ModelCfg.Provider == string(catwalk.InferenceProviderBedrock) ||
		largeModel.ModelCfg.Provider == string(catwalk.InferenceProviderBedrockEurope)

	if providerSupportsMedia {
		return messages
	}

	supportsImages := largeModel.CatwalkCfg.SupportsImages

	convertedMessages := make([]fantasy.Message, 0, len(messages))

	for _, msg := range messages {
		if msg.Role != fantasy.MessageRoleTool {
			convertedMessages = append(convertedMessages, msg)
			continue
		}

		textParts := make([]fantasy.MessagePart, 0, len(msg.Content))
		var mediaFiles []fantasy.FilePart

		for _, part := range msg.Content {
			toolResult, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
			if !ok {
				textParts = append(textParts, part)
				continue
			}

			if media, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](toolResult.Output); ok {
				if !supportsImages {
					// Model cannot process images. Replace with a text
					// placeholder and skip creating a synthetic user
					// message with FilePart, which would brick the
					// session on text-only models.
					textParts = append(textParts, fantasy.ToolResultPart{
						ToolCallID: toolResult.ToolCallID,
						Output: fantasy.ToolResultOutputContentText{
							Text: "[Image/media content not supported by this model]",
						},
						ProviderOptions: toolResult.ProviderOptions,
					})
					continue
				}

				decoded, err := base64.StdEncoding.DecodeString(media.Data)
				if err != nil {
					slog.Warn("Failed to decode media data", "error", err)
					textParts = append(textParts, part)
					continue
				}

				mediaFiles = append(mediaFiles, fantasy.FilePart{
					Data:      decoded,
					MediaType: media.MediaType,
					Filename:  fmt.Sprintf("tool-result-%s", toolResult.ToolCallID),
				})

				textParts = append(textParts, fantasy.ToolResultPart{
					ToolCallID: toolResult.ToolCallID,
					Output: fantasy.ToolResultOutputContentText{
						Text: "[Image/media content loaded - see attached file]",
					},
					ProviderOptions: toolResult.ProviderOptions,
				})
			} else {
				textParts = append(textParts, part)
			}
		}

		convertedMessages = append(convertedMessages, fantasy.Message{
			Role:    fantasy.MessageRoleTool,
			Content: textParts,
		})

		if len(mediaFiles) > 0 {
			convertedMessages = append(convertedMessages, fantasy.NewUserMessage(
				"Here is the media content from the tool result:",
				mediaFiles...,
			))
		}
	}

	return convertedMessages
}

// buildSummaryPrompt constructs the prompt text for session summarization.
func buildSummaryPrompt(todos []session.Todo) string {
	return "Provide a detailed summary of our conversation above." + todoSection(todos)
}

func todoSection(todos []session.Todo) string {
	if len(todos) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n\n## Current Todo List\n\n")
	for _, t := range todos {
		fmt.Fprintf(&sb, "- [%s] %s\n", t.Status, t.Content)
	}
	sb.WriteString("\nInclude these tasks and their statuses in your summary. ")
	sb.WriteString("Instruct the resuming assistant to use the `todos` tool to continue tracking progress on these tasks.")
	return sb.String()
}

func providerRetryLogFields(err *fantasy.ProviderError, delay time.Duration) []any {
	fields := []any{
		"retry_delay", delay.String(),
	}
	if err == nil {
		return fields
	}
	fields = append(fields, "status_code", err.StatusCode)
	if err.Title != "" {
		fields = append(fields, "title", err.Title)
	}
	if err.Message != "" {
		fields = append(fields, "message", err.Message)
	}
	return fields
}

// sanitizeToolInput validates tool call JSON from the provider.
// Malformed input is replaced with an empty object to prevent
// stuck conversations from truncated or malformed model output.
// The second return value indicates whether sanitization occurred.
func sanitizeToolInput(toolName, toolCallID, input string) (string, bool) {
	if !json.Valid([]byte(input)) {
		slog.Warn("Malformed tool call JSON from provider, replacing with empty object",
			"tool", toolName,
			"id", toolCallID,
			"input_len", len(input),
		)
		return "{}", true
	}
	return input, false
}

func (a *sessionAgent) WakeAllowed(sessionID string, deliverable jobevents.Deliverable) bool {
	unlock := a.lockDispatch(sessionID)
	defer unlock()
	plan := a.planWake(sessionID, deliverable)
	a.admission.mu.Lock()
	defer a.admission.mu.Unlock()
	return a.wakeAllowedLocked(sessionID, plan)
}
