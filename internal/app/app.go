// Package app wires together services, coordinates agents, and manages
// application lifecycle.
package app

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/cacheusage"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/app/branchsummaries"
	"github.com/Broderick-Westrope/anvil/internal/bouncer"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/filetracker"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/log"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/permission/decisionlog"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/secrets"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/update"
	"github.com/Broderick-Westrope/anvil/internal/version"
)

// UpdateAvailableMsg is sent when a new version is available.
type UpdateAvailableMsg struct {
	CurrentVersion string
	LatestVersion  string
	IsDevelopment  bool
}

type App struct {
	Sessions    session.Service
	Messages    message.Service
	Permissions permission.Service
	FileTracker filetracker.Service
	Queries     db.Querier

	AgentCoordinator agent.Coordinator
	// BranchSummaries runs the summaries offered when the user rewinds.
	BranchSummaries *branchsummaries.Service

	LSPManager *lsp.Manager

	// cacheUsage records per-call prompt-cache usage. It is closed by the
	// shutdown cleanup after agents have been cancelled.
	cacheUsage *cacheusage.Recorder

	// secrets masks credentials in every model request; nil when masking
	// is off.
	secrets *secrets.Detector

	config *config.ConfigStore
	// runWait is zero outside tests, meaning the default wait.
	runWait runWait
	// bouncer is the same Bouncer the permission service assesses with,
	// kept so ApplyConfig can swap its thresholds. Nil when unconfigured.
	bouncer *bouncer.Bouncer
	// reviewCompleter gives the bouncer's reviewer the small model once
	// the coordinator exists.
	reviewCompleter *smallCompleter

	serviceEventsWG *sync.WaitGroup
	eventsCtx       context.Context
	events          *pubsub.Broker[tea.Msg]
	updateAvailable atomic.Pointer[UpdateAvailableMsg]
	tuiWG           *sync.WaitGroup

	// global context and cleanup functions
	globalCtx          context.Context
	cleanupFuncs       []func(context.Context) error
	agentNotifications *pubsub.Broker[notify.Notification]
	jobEvents          *jobevents.Store
	jobWaker           *jobWaker
	wakerOnce          sync.Once
	// sessionRoots finds a session's root; an App built without New gets
	// one on first use.
	sessionRoots func(ctx context.Context, sessionID string) string
	rootsOnce    sync.Once
	jobs         *jobLifecycle // Nil when job persistence is unavailable.
	coordHooks   coordinatorHooks
	kept         keptJobs
}

// New initializes a new application instance.
func New(ctx context.Context, conn *sql.DB, store *config.ConfigStore) (*App, error) {
	q := db.New(conn)
	recorder := decisionlog.New(q)
	cacheUsage := cacheusage.New(q)
	logs := []namedLog{
		{name: "permission decision log", log: recorder},
		{name: "cache usage log", log: cacheUsage},
	}
	// Prune old rows once at startup in the background.
	go startupPrune(ctx, "permission decisions", func(ctx context.Context) error {
		return decisionlog.Prune(ctx, q, time.Now())
	})
	go startupPrune(ctx, "step usage", func(ctx context.Context) error {
		return cacheusage.Prune(ctx, q, time.Now())
	})
	store.SetBouncerValidator(func(b *config.Bouncer) error {
		return BouncerThresholds(b).Validate()
	})
	sessions := session.NewService(q, conn)
	messages := message.NewService(q, message.WithConn(conn))
	cfg := store.Config()
	yoloLevel := store.Overrides().YoloLevel
	var configRules []config.PermissionRule
	if cfg.Permissions != nil {
		configRules = cfg.Permissions.Rules
	}
	roots := SessionRoots(sessions)
	permOpts := []permission.Option{permission.WithDecisionRecorder(recorder), permission.WithSessionRoots(roots)}
	var bnc *bouncer.Bouncer
	completer := &smallCompleter{}
	if ta := store.TrustedBouncer(); ta != nil {
		if setup, ok := buildBouncerOption(ta, sessions, messages); ok {
			permOpts = append(permOpts, setup.option)
			if opt, ok := buildReviewOption(ta.Config, sessions, messages, completer); ok {
				permOpts = append(permOpts, opt)
			}
			bnc = setup.bouncer
			slog.Info("Bouncer configured",
				"mode", cmp.Or(ta.Config.Mode, config.BouncerOff),
				"model", ta.Config.Model)
			go warmBouncer(ctx, setup.bouncer, setup.mode)
		}
	}

	app := &App{
		Sessions:    sessions,
		Messages:    messages,
		Permissions: permission.NewPermissionService(store.WorkingDir(), yoloLevel, configRules, store, permOpts...),
		FileTracker: filetracker.NewService(q),
		Queries:     q,
		LSPManager:  lsp.NewManager(store),
		cacheUsage:  cacheUsage,

		globalCtx: ctx,

		config:          store,
		bouncer:         bnc,
		reviewCompleter: completer,

		events:             pubsub.NewBroker[tea.Msg](),
		serviceEventsWG:    &sync.WaitGroup{},
		tuiWG:              &sync.WaitGroup{},
		agentNotifications: pubsub.NewBroker[notify.Notification](),
		sessionRoots:       roots,
	}

	mgr := shell.GetBackgroundShellManager()
	app.startJobPersistence(ctx, q, mgr, store.Overrides().InstanceID)
	app.jobEvents = jobevents.NewStore(app.jobOwner(mgr))
	if app.jobs != nil {
		if err := app.jobEvents.Persist(ctx, q, app.jobs.store.InstanceID()); err != nil {
			slog.Warn("Failed to load background job events; new events will not survive a restart", "error", err)
		}
	}
	mgr.SetEventSink(app.jobEvents)
	app.jobWaker = newJobWaker(app.jobEvents, sessions)
	go app.jobWaker.run(ctx)

	app.BranchSummaries = branchsummaries.New(ctx, app.branchSummaryCoordinator)

	app.setupEvents()

	// Sample memory and event-broker health in the background so
	// allocation storms are diagnosable from logs post-hoc.
	app.startMemoryMonitor(ctx)

	// Check for updates in the background.
	go app.checkForUpdates(ctx, update.Default)
	// The detector exists before any token refresh or MCP connection, so
	// the credentials they produce are known from the first request.
	app.secrets = newSecretsDetector(ctx, store, q, os.Environ())
	mcp.SetSecretDetector(app.secrets)
	// ChatGPT and Grok model catalogs are fetched at login; renew them
	// once per start so they follow plan changes.
	go func() {
		refreshCtx, cancel := context.WithTimeout(ctx, subscriptionRefreshTimeout)
		defer cancel()
		store.RefreshSubscriptionModels(refreshCtx)
	}()

	// Arm initialization synchronously before launching it so WaitForInit
	// blocks for the in-flight init instead of racing the goroutine and
	// returning before any MCP tools register.
	mcp.ArmInit()
	go mcp.Initialize(ctx, app.Permissions, store, q)

	// Release the shared database connection on shutdown. The pool
	// closes the underlying *sql.DB when the last reference is released.
	// Cleanup funcs run concurrently, so the decision log and step usage
	// recorder are flushed here first. If a flush times out the connection
	// is left open, since that recorder is still writing and the process
	// is exiting anyway.
	app.cleanupFuncs = append(
		app.cleanupFuncs,
		func(ctx context.Context) error {
			if err := closeLogs(ctx, logs...); err != nil {
				return fmt.Errorf("logs did not flush before shutdown: %w", err)
			}
			return db.ReleaseGlobal()
		},
		func(ctx context.Context) error { return mcp.Close(ctx) },
	)

	// LSP tracking doesn't depend on agent configuration, so it is wired
	// up before the unconfigured early return. Onboarding only initialises
	// agents, so a session that starts unconfigured would otherwise never
	// report LSP state or reap idle clients.
	app.LSPManager.SetCallback(func(name string, client *lsp.Client) {
		if client == nil {
			updateLSPState(name, lsp.StateUnstarted, nil, nil, 0)
			return
		}
		client.SetDiagnosticsCallback(updateLSPDiagnostics)
		updateLSPState(name, client.GetServerState(), nil, client, 0)
	})

	// TrackConfigured must run after SetCallback so the callback is already
	// installed when configured-but-not-yet-started LSPs are announced.
	go app.LSPManager.TrackConfigured(ctx)
	go app.LSPManager.StartIdleReaper(ctx)

	// TODO: remove the concept of agent config, most likely.
	if !cfg.IsConfigured() {
		slog.Warn("No agent configuration found")
		return app, nil
	}
	if err := app.InitOrchestratorAgent(ctx); err != nil {
		return nil, initFailure(ctx, err, logs...)
	}

	return app, nil
}

// Config returns the pure-data configuration.
func (app *App) Config() *config.Config {
	return app.config.Config()
}

// Store returns the config store.
func (app *App) Store() *config.ConfigStore {
	return app.config
}

// PermissionUnresolvedCount returns how many logged permission decisions
// since the given time were not resolved by a configured rule.
func (app *App) PermissionUnresolvedCount(ctx context.Context, since time.Time) (int, error) {
	return decisionlog.CountUnresolvedSince(ctx, app.Queries, since)
}

// Events returns a per-caller subscription channel for application events.
// Each caller receives its own channel; all callers receive every event.
func (app *App) Events(ctx context.Context) <-chan pubsub.Event[tea.Msg] {
	return app.events.Subscribe(ctx)
}

// SendEvent publishes a message to all event subscribers.
func (app *App) SendEvent(msg tea.Msg) {
	app.events.Publish(pubsub.UpdatedEvent, msg)
}

// AgentNotifications returns the broker for agent notification events.
func (app *App) AgentNotifications() *pubsub.Broker[notify.Notification] {
	return app.agentNotifications
}

// resolveSession resolves which session to use for a non-interactive run
// If continueSessionID is set, it looks up that session by ID
// If useLast is set, it returns the most recently updated top-level session
// Otherwise, it creates a new session.
func (app *App) resolveSession(ctx context.Context, continueSessionID string, useLast bool) (session.Session, error) {
	switch {
	case continueSessionID != "":
		if app.Sessions.IsAgentToolSession(continueSessionID) {
			return session.Session{}, fmt.Errorf("cannot continue an agent tool session: %s", continueSessionID)
		}
		sess, err := app.Sessions.Get(ctx, continueSessionID)
		if err != nil {
			return session.Session{}, fmt.Errorf("session not found: %s", continueSessionID)
		}
		if !sess.Conversational() {
			return session.Session{}, fmt.Errorf("cannot continue a child session: %s", continueSessionID)
		}
		return sess, nil

	case useLast:
		workingDir := app.config.WorkingDir()
		sess, err := app.Sessions.GetLast(ctx, workingDir)
		if err != nil {
			return session.Session{}, fmt.Errorf("no sessions found to continue")
		}
		return sess, nil

	default:
		workingDir := app.config.WorkingDir()
		return app.Sessions.Create(ctx, agent.DefaultSessionName, workingDir)
	}
}

// RunNonInteractive runs prompt to completion and streams the reply to
// output. onResponse is called when the reply starts or the run ends, and
// may be called more than once.
func (app *App) RunNonInteractive(ctx context.Context, output io.Writer, prompt, largeModel, smallModel, reasoningEffort string, onResponse func(), continueSessionID string, useLast bool) error {
	slog.Info("Running in non-interactive mode")

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if largeModel != "" || smallModel != "" {
		if err := app.overrideModelsForNonInteractive(ctx, largeModel, smallModel); err != nil {
			return fmt.Errorf("failed to override models: %w", err)
		}
	}
	if reasoningEffort != "" {
		if err := app.overrideReasoningEffort(ctx, reasoningEffort); err != nil {
			return err
		}
	}

	// Wait for MCP initialization to complete before reading MCP tools.
	if err := mcp.WaitForInit(ctx); err != nil {
		return fmt.Errorf("failed to wait for MCP initialization: %w", err)
	}

	// force update of agent models before running so mcp tools are loaded
	app.AgentCoordinator.UpdateModels(ctx)

	defer onResponse()

	sess, err := app.resolveSession(ctx, continueSessionID, useLast)
	if err != nil {
		return fmt.Errorf("failed to create session for non-interactive mode: %w", err)
	}

	if continueSessionID != "" || useLast {
		slog.Info("Continuing session for non-interactive run", "session_id", sess.ID)
	} else {
		slog.Info("Created session for non-interactive run", "session_id", sess.ID)
	}

	// Automatically approve all permission requests for this non-interactive
	// session.
	app.Permissions.AutoApproveSession(sess.ID)

	type response struct {
		result *fantasy.AgentResult
		err    error
	}
	done := make(chan response, 1)

	go func(ctx context.Context, sessionID, prompt string) {
		result, err := app.runWhenFree(ctx, sess.ID, prompt)
		if err != nil {
			done <- response{
				err: fmt.Errorf("failed to start agent processing stream: %w", err),
			}
			return
		}
		done <- response{
			result: result,
		}
	}(ctx, sess.ID, prompt)

	messageEvents := app.Messages.Subscribe(ctx)
	printer := &streamPrinter{output: output, sessionID: sess.ID, onReply: onResponse, readBytes: make(map[string]int)}

	defer func() {
		// Always print a newline at the end. If output is a TTY this will
		// prevent the prompt from overwriting the last line of output.
		_, _ = fmt.Fprintln(output)
	}()

	for {
		select {
		case result := <-done:
			onResponse()
			return runFailure(sess.ID, result.err)

		case event := <-messageEvents:
			if err := printer.print(event.Payload); err != nil {
				return err
			}

		case <-ctx.Done():
			onResponse()
			return ctx.Err()
		}
	}
}

// runWait is how long a non-interactive run waits for another process to
// finish with its session, retrying every retry until limit.
type runWait struct {
	retry time.Duration
	limit time.Duration
}

// runWhenFree runs prompt in sessionID, waiting while another live process
// runs the session: its turn may be ending, as when /wrap closes its window
// and hands the session to a background run. A refusal runs nothing, so
// retrying is safe.
func (app *App) runWhenFree(ctx context.Context, sessionID, prompt string) (*fantasy.AgentResult, error) {
	wait := app.runWait
	if wait.limit == 0 {
		wait = runWait{retry: time.Second, limit: 30 * time.Second}
	}
	deadline := time.Now().Add(wait.limit)
	for {
		result, err := app.AgentCoordinator.Run(ctx, sessionID, prompt)
		if !errors.Is(err, agent.ErrWrongHost) || time.Now().Add(wait.retry).After(deadline) {
			return result, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait.retry):
		}
	}
}

// runFailure is how a non-interactive run in sessionID that ended with err
// fails: cancelling it isn't a failure, and a session another process
// runs is named with that process.
func runFailure(sessionID string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, agent.ErrRequestCancelled) {
		slog.Debug("Non-interactive: agent processing cancelled", "session_id", sessionID)
		return nil
	}
	var wrong *agent.WrongHostError
	if errors.As(err, &wrong) {
		return fmt.Errorf("session %s: %w", sessionID, wrong)
	}
	return fmt.Errorf("agent processing failed: %w", err)
}

func (app *App) UpdateAgentModel(ctx context.Context) error {
	if app.AgentCoordinator == nil {
		return fmt.Errorf("agent configuration is missing")
	}
	return app.AgentCoordinator.UpdateModels(ctx)
}

// overrideReasoningEffort sets the large model's reasoning effort for this
// run only, after checking the model supports it, then rebuilds the agent.
func (app *App) overrideReasoningEffort(ctx context.Context, effort string) error {
	cfg := app.config.Config()
	selected, ok := cfg.Models[config.SelectedModelTypeLarge]
	if !ok {
		return fmt.Errorf("no large model selected; set one with --model")
	}
	if err := cfg.ValidateReasoningEffort(selected.Provider, selected.Model, effort); err != nil {
		return err
	}
	selected.ReasoningEffort = effort
	slog.Info("Overriding reasoning effort for non-interactive run",
		"provider", selected.Provider, "model", selected.Model, "reasoning_effort", effort)
	app.config.OverridePreferredModel(config.SelectedModelTypeLarge, selected)
	return app.AgentCoordinator.UpdateModels(ctx)
}

// overrideModelsForNonInteractive parses the model strings and temporarily
// overrides the model configurations, then rebuilds the agent.
// Format: "model-name" (searches all providers) or "provider/model-name".
// Model matching is case-insensitive.
// If largeModel is provided but smallModel is not, the small model defaults to
// the provider's default small model.
func (app *App) overrideModelsForNonInteractive(ctx context.Context, largeModel, smallModel string) error {
	providers := app.config.Config().Providers.Copy()

	largeMatches, smallMatches, err := findModels(providers, largeModel, smallModel)
	if err != nil {
		return err
	}

	var largeProviderID string

	// Override large model.
	if largeModel != "" {
		found, err := validateMatches(largeMatches, largeModel, "large")
		if err != nil {
			return err
		}
		largeProviderID = found.provider
		slog.Info("Overriding large model for non-interactive run", "provider", found.provider, "model", found.modelID)
		app.config.OverridePreferredModel(config.SelectedModelTypeLarge, config.SelectedModel{
			Provider: found.provider,
			Model:    found.modelID,
		})
	}

	// Override small model.
	switch {
	case smallModel != "":
		found, err := validateMatches(smallMatches, smallModel, "small")
		if err != nil {
			return err
		}
		slog.Info("Overriding small model for non-interactive run", "provider", found.provider, "model", found.modelID)
		app.config.OverridePreferredModel(config.SelectedModelTypeSmall, config.SelectedModel{
			Provider: found.provider,
			Model:    found.modelID,
		})

	case largeModel != "":
		// No small model specified, but large model was - use provider's default.
		smallCfg := app.GetDefaultSmallModel(largeProviderID)
		app.config.OverridePreferredModel(config.SelectedModelTypeSmall, smallCfg)
	}

	return app.AgentCoordinator.UpdateModels(ctx)
}

// GetDefaultSmallModel returns the default small model for the given
// provider. Falls back to the large model if no default is found.
func (app *App) GetDefaultSmallModel(providerID string) config.SelectedModel {
	cfg := app.config.Config()
	largeModelCfg := cfg.Models[config.SelectedModelTypeLarge]

	// Find the provider in the known providers list to get its default small model.
	knownProviders, _ := config.Providers(cfg)
	var knownProvider *catwalk.Provider
	for _, p := range knownProviders {
		if string(p.ID) == providerID {
			knownProvider = &p
			break
		}
	}

	// For unknown/local providers, use the large model as small.
	if knownProvider == nil {
		slog.Warn("Using large model as small model for unknown provider", "provider", providerID, "model", largeModelCfg.Model)
		return largeModelCfg
	}

	// A ChatGPT or Grok login serves only the models its plan grants, so
	// the small model has to come from that catalog too.
	if pc, ok := cfg.Providers.Get(providerID); ok {
		if sub := pc.SubscriptionModels(); len(sub) > 0 {
			small := subscriptionSmallModel(sub)
			slog.Info("Using subscription small model", "provider", providerID, "model", small.ID)
			return config.SelectedModel{
				Provider:        providerID,
				Model:           small.ID,
				MaxTokens:       small.DefaultMaxTokens,
				ReasoningEffort: small.DefaultReasoningEffort,
			}
		}
	}

	defaultSmallModelID := knownProvider.DefaultSmallModelID
	model := cfg.GetModel(providerID, defaultSmallModelID)
	if model == nil {
		slog.Warn("Default small model not found, using large model", "provider", providerID, "model", largeModelCfg.Model)
		return largeModelCfg
	}

	slog.Info("Using provider default small model", "provider", providerID, "model", defaultSmallModelID)
	return config.SelectedModel{
		Provider:        providerID,
		Model:           defaultSmallModelID,
		MaxTokens:       model.DefaultMaxTokens,
		ReasoningEffort: model.DefaultReasoningEffort,
	}
}

// subscriptionSmallModel picks a lightweight model from a subscription
// catalog: a "mini" or "fast" variant if there is one, else the last entry
// (catalogs list heavier models first). models must not be empty.
func subscriptionSmallModel(models []catwalk.Model) catwalk.Model {
	for _, marker := range []string{"mini", "fast"} {
		for _, m := range models {
			if strings.Contains(m.ID, marker) {
				return m
			}
		}
	}
	return models[len(models)-1]
}

func (app *App) setupEvents() {
	ctx, cancel := context.WithCancel(app.globalCtx)
	app.eventsCtx = ctx
	setupSubscriber(ctx, app.serviceEventsWG, "sessions", app.Sessions.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "messages", app.Messages.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "permissions", app.Permissions.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "permissions-notifications", app.Permissions.SubscribeNotifications, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "agent-notifications", app.agentNotifications.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "mcp", mcp.SubscribeEvents, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "lsp", SubscribeLSPEvents, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "skills", skills.SubscribeEvents, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "branch-summaries", app.BranchSummaries.Subscribe, app.events)
	cleanupFunc := func(context.Context) error {
		cancel()
		app.serviceEventsWG.Wait()
		app.events.Shutdown()
		return nil
	}
	app.cleanupFuncs = append(app.cleanupFuncs, cleanupFunc)
}

func setupSubscriber[T any](
	ctx context.Context,
	wg *sync.WaitGroup,
	name string,
	subscriber func(context.Context) <-chan pubsub.Event[T],
	broker *pubsub.Broker[tea.Msg],
) {
	wg.Go(func() {
		subCh := subscriber(ctx)
		for {
			select {
			case event, ok := <-subCh:
				if !ok {
					slog.Debug("Subscription channel closed", "name", name)
					return
				}
				// Preserve delivery semantics across the fan-in hop:
				// terminal events (message finished, tool result,
				// error, cancel) are published must-deliver at the
				// source and must not be downgraded to the lossy
				// path here, or the UI can miss the final state of a
				// streamed message under channel contention.
				if event.MustDeliver {
					broker.PublishMustDeliver(ctx, pubsub.UpdatedEvent, tea.Msg(event))
				} else {
					broker.Publish(pubsub.UpdatedEvent, tea.Msg(event))
				}
			case <-ctx.Done():
				slog.Debug("Subscription cancelled", "name", name)
				return
			}
		}
	})
}

func (app *App) InitOrchestratorAgent(ctx context.Context) error {
	orchestratorAgentCfg := app.config.Config().Agents[config.AgentOrchestrator]
	if orchestratorAgentCfg.ID == "" {
		return fmt.Errorf("orchestrator agent configuration is missing")
	}
	var err error
	// The app's own context, not the caller's: background task calls run
	// under the coordinator's and must end when Anvil does.
	app.AgentCoordinator, err = agent.NewCoordinator(
		app.globalCtx,
		app.config,
		app.Sessions,
		app.Messages,
		app.Permissions,
		app.FileTracker,
		app.LSPManager,
		app.agentNotifications,
		app.jobEvents,
		app.jobArchive(),
		app.jobWaker.trigger,
		app.jobWaker.shellWakes.Load,
		app.cacheUsage,
		app.coordinatorOptions()...,
	)
	if err != nil {
		slog.Error("Failed to create orchestrator agent", "err", err)
		return err
	}
	app.jobWaker.setAgent(app.AgentCoordinator)
	app.reviewCompleter.set(app.AgentCoordinator)
	setupSubscriber(app.eventsCtx, app.serviceEventsWG, "subagent-steers", app.AgentCoordinator.SubscribeSubagentEvents, app.events)
	setupSubscriber(app.eventsCtx, app.serviceEventsWG, "subagent-calls", app.AgentCoordinator.SubscribeSubagentCalls, app.events)
	setupSubscriber(app.eventsCtx, app.serviceEventsWG, "lead-questions", app.AgentCoordinator.SubscribeLeadQuestions, app.events)
	setupSubscriber(app.eventsCtx, app.serviceEventsWG, "session-busy", app.AgentCoordinator.SubscribeSessionBusy, app.events)
	app.callCoordinatorHooks(app.AgentCoordinator)
	return nil
}

// branchSummaryCoordinator returns the current coordinator for branch
// summaries, or nil before it exists.
func (app *App) branchSummaryCoordinator() branchsummaries.Coordinator {
	if app.AgentCoordinator == nil {
		return nil
	}
	return app.AgentCoordinator
}

// startJobPersistence persists published jobs in the global database
// so they survive eviction and restarts, as instanceID when a restart
// passed one. On failure, jobs run in memory only.
func (app *App) startJobPersistence(ctx context.Context, q db.Querier, mgr *shell.BackgroundShellManager, instanceID string) {
	jobs, err := newJobLifecycle(q, jobstore.DefaultLogDir(), instanceID)
	if err == nil {
		err = jobs.Start(ctx)
	}
	if err != nil {
		slog.Warn("Failed to start background job persistence; jobs will not survive a restart", "error", err)
		return
	}
	app.jobs = jobs
	mgr.SetRecorder(jobs.store)
}

// jobOwner resolves the session that owns a job, falling back to the
// persisted record for jobs no longer in memory.
func (app *App) jobOwner(mgr *shell.BackgroundShellManager) jobevents.OwnerFunc {
	return func(id string) (string, bool) {
		if bs, ok := mgr.Get(id); ok {
			return bs.Info().SessionID, true
		}
		if app.jobs == nil {
			return "", false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rec, ok, err := app.jobs.store.Get(ctx, id)
		if err != nil || !ok {
			return "", false
		}
		return rec.Info.SessionID, true
	}
}

// jobArchive returns the persisted job store for the job tools, or nil.
func (app *App) jobArchive() tools.JobArchive {
	if app.jobs == nil {
		return nil
	}
	return app.jobs.store
}

// EnableJobWake lets finished background subagent results start turns
// for idle sessions open in the TUI, and shell job events too when
// options.background_jobs.wake_on_event is set. Only the interactive TUI
// calls it; `anvil run` never wakes, so it never runs task calls in the
// background.
func (app *App) EnableJobWake() {
	app.jobWaker.shellWakes.Store(app.config.Config().Options.WakeOnJobEvent())
	app.jobWaker.enabled.Store(true)
	app.jobWaker.trigger("")
	// Only a process that can wake sessions adopts the background calls
	// of dead ones, so the first pass waits for this rather than the
	// next heartbeat.
	if app.jobs != nil {
		app.jobs.setOnTick(app.adoptBackgroundCalls)
		app.jobs.tick(app.globalCtx)
	}
}

// EnableHostWakes makes this process a host for dir: a session no client
// views also wakes when it's one this host runs (in dir or, in the chief
// host, the chief alone) and no connected client navigated away from it,
// for notices this instance created. Call it before EnableJobWake.
func (app *App) EnableHostWakes(dir string) {
	app.jobWaker.enableHostWakes(dir, func() string { return app.config.Overrides().ChiefSessionID })
}

// waker returns the job waker. An App built without New, as tests build
// one, gets a waker that keeps presence but never wakes a session.
func (app *App) waker() *jobWaker {
	app.wakerOnce.Do(func() {
		if app.jobWaker == nil {
			app.jobWaker = newJobWaker(jobevents.NewStore(nil), app.Sessions)
		}
	})
	return app.jobWaker
}

// SetComposerState tells the job waker whether a session is open in the
// TUI and whether its composer has a draft or is navigating.
func (app *App) SetComposerState(sessionID string, open, hasDraft, navigating bool) {
	app.waker().SetComposerState(sessionID, open, hasDraft, navigating)
}

// SetClientPresence tells the job waker what clientID reports about
// sessionID. A session is woken only when some client has it open and no
// attentive client holds it with a draft or branch navigation.
func (app *App) SetClientPresence(clientID, sessionID string, p Presence) {
	app.waker().SetClientPresence(clientID, sessionID, p)
}

// HerdrTab returns the Herdr tab of the most recently focused client
// viewing sessionID, or "" when none with a tab does.
func (app *App) HerdrTab(sessionID string) string {
	return app.waker().HerdrTab(sessionID)
}

// HerdrPanes returns the Herdr panes of the clients viewing a session,
// most recently focused first.
func (app *App) HerdrPanes() []string {
	return app.waker().herdrPanes()
}

// ViewedSessions returns, sorted, the sessions some client has open.
func (app *App) ViewedSessions() []string {
	return app.waker().viewedSessions()
}

// SessionViewers returns the clients viewing each viewed session, sorted.
func (app *App) SessionViewers() map[string][]string {
	return app.waker().sessionViewers()
}

// SessionRoot returns sessionID's root session, or "" when a lookup
// fails.
func (app *App) SessionRoot(ctx context.Context, sessionID string) string {
	app.rootsOnce.Do(func() {
		if app.sessionRoots == nil {
			app.sessionRoots = SessionRoots(app.Sessions)
		}
	})
	return app.sessionRoots(ctx, sessionID)
}

// ForgetClient drops everything clientID reported to the job waker, as
// when it disconnects.
func (app *App) ForgetClient(clientID string) {
	app.waker().ForgetClient(clientID)
}

// Subscribe sends events to the TUI as tea.Msgs.
func (app *App) Subscribe(program *tea.Program) {
	defer log.RecoverPanic("app.Subscribe", func() {
		slog.Info("TUI subscription panic: attempting graceful shutdown")
		program.Quit()
	})

	app.tuiWG.Add(1)
	tuiCtx, tuiCancel := context.WithCancel(app.globalCtx)
	app.cleanupFuncs = append(app.cleanupFuncs, func(context.Context) error {
		slog.Debug("Cancelling TUI message handler")
		tuiCancel()
		app.tuiWG.Wait()
		return nil
	})
	defer app.tuiWG.Done()

	events := app.events.Subscribe(tuiCtx)
	for {
		select {
		case <-tuiCtx.Done():
			slog.Debug("TUI message handler shutting down")
			return
		case ev, ok := <-events:
			if !ok {
				slog.Debug("TUI message channel closed")
				return
			}
			program.Send(ev.Payload)
		}
	}
}

// startupPrune runs prune with a 30 second deadline and logs failure,
// which only means the table keeps extra rows until the next start. It
// returns prune's error.
func startupPrune(ctx context.Context, what string, prune func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := prune(ctx); err != nil {
		slog.Warn("Failed to prune "+what, "error", err)
		return err
	}
	return nil
}

// logCloser is an asynchronous log writer such as the permission decision
// log or the step usage recorder.
type logCloser interface {
	Close(ctx context.Context) error
}

// namedLog pairs a log with the name its close errors are reported under.
type namedLog struct {
	name string
	log  logCloser
}

// closeLogs flushes and closes logs concurrently, so a slow log cannot use
// up ctx before the others get to flush. It joins their errors.
func closeLogs(ctx context.Context, logs ...namedLog) error {
	errs := make([]error, len(logs))
	var wg sync.WaitGroup
	for i, l := range logs {
		wg.Go(func() {
			if err := l.log.Close(ctx); err != nil {
				errs[i] = fmt.Errorf("%s: %w", l.name, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// initFailure closes logs after orchestrator initialization fails and
// returns the initialization error joined with any close error, so neither
// is lost.
func initFailure(ctx context.Context, err error, logs ...namedLog) error {
	return errors.Join(
		fmt.Errorf("failed to initialize orchestrator agent: %w", err),
		closeLogs(ctx, logs...),
	)
}

// subscriptionRefreshTimeout bounds the startup refresh of the ChatGPT and
// Grok model catalogs.
const subscriptionRefreshTimeout = 30 * time.Second

// backgroundJobsShutdownWait bounds how long shutdown waits for agent
// background jobs such as title generation.
const backgroundJobsShutdownWait = 2 * time.Second

// waitWithTimeout runs wait and reports whether it returned within timeout.
// On timeout wait keeps running in the background.
func waitWithTimeout(wait func(), timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// Shutdown performs a graceful shutdown of the application.
func (app *App) Shutdown() {
	start := time.Now()
	defer func() { slog.Debug("Shutdown took " + time.Since(start).String()) }()

	// Stop job wakes, publications, and job events before canceling
	// agents, so nothing new starts while they unwind.
	if app.jobWaker != nil {
		app.jobWaker.close()
	}
	mgr := shell.GetBackgroundShellManager()
	mgr.BeginShutdown()

	// Branch summaries run agents too; end them before the coordinator
	// cancels everything, so they report and clean up their sessions.
	if app.BranchSummaries != nil {
		app.BranchSummaries.Shutdown()
	}

	// First, cancel all agents and wait for them to finish. This must complete
	// before closing the DB so agents can finish writing their state.
	if app.AgentCoordinator != nil {
		// Background task calls first: CancelAll reaches only admitted
		// runs, and a call it cancels reads as failed, not interrupted.
		interruptCtx, cancelInterrupt := context.WithTimeout(context.Background(), backgroundInterruptWait)
		app.AgentCoordinator.InterruptBackgroundTasks(interruptCtx)
		cancelInterrupt()
		app.AgentCoordinator.CancelAll()
		// Title generation outlives cancellation. Give it a short window
		// to land its title and usage rows before the recorder and DB
		// close, but never hold up shutdown for long.
		if w, ok := app.AgentCoordinator.(interface{ WaitBackgroundJobs() }); ok {
			if !waitWithTimeout(w.WaitBackgroundJobs, backgroundJobsShutdownWait) {
				slog.Warn("Timed out waiting for agent background jobs to finish")
			}
		}
	}

	// Shared shutdown context for all timeout-bounded cleanup.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// CancelAll stops waiting once runs are no longer busy, but a wake
	// run may still be writing its last state. Let it finish before job
	// events and the DB are closed below.
	if app.jobWaker != nil && !app.jobWaker.wait(shutdownCtx) {
		slog.Warn("Timed out waiting for job wake runs to finish")
	}

	// Drain any debounced message updates before the DB-close cleanup
	// runs in the parallel block below. message.Service buffers
	// streaming deltas (see internal/message/message.go) and we must
	// land them while the connection is still open.
	if app.Messages != nil {
		if err := app.Messages.FlushAll(shutdownCtx); err != nil {
			slog.Error("Failed to flush pending message updates on shutdown", "error", err)
		}
	}

	exited, abandoned := mgr.KillAll(shutdownCtx)
	app.finishJobs(mgr, exited, abandoned)

	// Killing jobs may have used up shutdownCtx, so the remaining
	// cleanup gets its own deadline.
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCleanup()

	// Now run remaining cleanup tasks in parallel.
	var wg sync.WaitGroup

	// Shutdown all LSP clients.
	wg.Go(func() {
		app.LSPManager.KillAll(cleanupCtx)
	})

	// Call all cleanup functions.
	for _, cleanup := range app.cleanupFuncs {
		if cleanup != nil {
			wg.Go(func() {
				if err := cleanup(cleanupCtx); err != nil {
					slog.Error("Failed to cleanup app properly on shutdown", "error", err)
				}
			})
		}
	}
	wg.Wait()
}

// finishJobs fences background jobs off from the database and records
// how they ended: anvil_exit for jobs that exited during shutdown and
// abandoned for jobs that outlived the kill. It then saves pending job
// events and stops job persistence, after which nothing job-related
// writes to the database.
func (app *App) finishJobs(mgr *shell.BackgroundShellManager, exited, abandoned []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	unfinalized := mgr.Close(ctx)
	if app.jobs != nil {
		for _, job := range unfinalized {
			reason := shutdownEndReason(job, exited, abandoned)
			if err := app.jobs.store.Finalize(ctx, job.ID, job.Info, reason, job.Stats); err != nil {
				slog.Warn("Failed to record background job end state on shutdown", "id", job.ID, "error", err)
			}
		}
	}

	if app.jobEvents != nil {
		if err := app.jobEvents.Flush(ctx); err != nil {
			slog.Warn("Failed to save background job events on shutdown", "error", err)
		}
		app.jobEvents.Close(ctx)
	}
	if app.jobs != nil {
		app.jobs.Close(ctx)
	}
}

func shutdownEndReason(job shell.UnfinalizedJob, exited, abandoned []string) string {
	switch {
	case slices.Contains(abandoned, job.ID):
		return shell.EndAbandoned
	case slices.Contains(exited, job.ID):
		return shell.EndAnvilExit
	case job.EndReason != "":
		return job.EndReason
	case job.Info.Done:
		return shell.EndAnvilExit
	default:
		return shell.EndAbandoned
	}
}

// checkForUpdates checks for available updates.
func (app *App) checkForUpdates(ctx context.Context, client update.Client) {
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	info, err := update.Check(checkCtx, version.Version, client)
	if err != nil || !info.Available() {
		return
	}
	msg := UpdateAvailableMsg{
		CurrentVersion: info.Current,
		LatestVersion:  info.Latest,
		IsDevelopment:  info.IsDevelopment(),
	}
	app.updateAvailable.Store(&msg)
	app.events.Publish(pubsub.UpdatedEvent, msg)
}

// UpdateAvailable returns the newer release the start's update check
// found, for a host to tell its clients.
func (app *App) UpdateAvailable() (UpdateAvailableMsg, bool) {
	msg := app.updateAvailable.Load()
	if msg == nil {
		return UpdateAvailableMsg{}, false
	}
	return *msg, true
}
