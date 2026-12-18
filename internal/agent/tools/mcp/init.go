// Package mcp provides functionality for managing Model Context Protocol (MCP)
// clients within the Anvil application.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func parseLevel(level mcp.LoggingLevel) slog.Level { //nolint:staticcheck
	switch level {
	case "info":
		return slog.LevelInfo
	case "notice":
		return slog.LevelInfo
	case "warning":
		return slog.LevelWarn
	default:
		return slog.LevelDebug
	}
}

// ClientSession wraps an mcp.ClientSession with a context cancel function so
// that the context created during session establishment is properly cleaned up
// on close.
type ClientSession struct {
	*mcp.ClientSession
	cancel context.CancelFunc
}

// Close cancels the session context and then closes the underlying session.
func (s *ClientSession) Close() error {
	s.cancel()
	return s.ClientSession.Close()
}

var (
	sessions  = csync.NewMap[string, *ClientSession]()
	states    = csync.NewMap[string, ClientInfo]()
	broker    = pubsub.NewBroker[Event]()
	initOnce  sync.Once
	initDone  = make(chan struct{})
	dbQueries db.Querier // Set during Initialize, used for OAuth token storage.

	// authNotifyTimes tracks the last time an EventNeedsAuth was
	// published for each server. Used by shouldNotifyAuth to dedup
	// notifications within AuthNotifyDedup.
	authNotifyTimes = csync.NewMap[string, time.Time]()

	// authNotifyMu serialises the read-check-write in shouldNotifyAuth.
	// csync.Map synchronises individual Get/Set calls but not compound
	// check-and-update, so two concurrent callers could both pass the
	// dedup window check and both publish EventNeedsAuth.
	authNotifyMu sync.Mutex

	// initStarted records whether Initialize has been armed. WaitForInit only
	// blocks once initialization is expected; coordinators built outside app
	// startup never arm it and so must not wait forever.
	initMu      sync.Mutex
	initStarted bool

	// renewMus serializes lazy session renewals per server so concurrent tool
	// calls cannot race to rebuild the same session.
	renewMusMu sync.Mutex
	renewMus   = map[string]*sync.Mutex{}

	// sessionParentCtx is the long-lived context MCP sessions hang off.
	// createSession derives each session's context from its ctx argument,
	// so connections made outside Initialize's loop (ConnectDeferred) must
	// not pass a request-scoped context — the session's stdio subprocess
	// would be killed the moment that context is canceled. Set once during
	// Initialize; falls back to context.Background() when unset (tests,
	// coordinators built outside app startup).
	sessionParentMu  sync.Mutex
	sessionParentCtx context.Context

	// newSession creates a client session. It is a seam so tests can exercise
	// renewal concurrency without spawning a real transport.
	newSession = createSession
)

// setSessionParentCtx records the long-lived context for deferred
// connections.
func setSessionParentCtx(ctx context.Context) {
	sessionParentMu.Lock()
	defer sessionParentMu.Unlock()
	sessionParentCtx = ctx
}

// sessionParent returns the long-lived context deferred connections
// should use, defaulting to context.Background().
func sessionParent() context.Context {
	sessionParentMu.Lock()
	defer sessionParentMu.Unlock()
	if sessionParentCtx != nil {
		return sessionParentCtx
	}
	return context.Background()
}

// ArmInit marks that MCP initialization is expected so WaitForInit blocks
// until it completes. Call this synchronously before launching Initialize in a
// goroutine; otherwise WaitForInit could observe the not-yet-started state and
// return early, letting the tool list be read before MCP tools register.
// Initialize also arms itself defensively for callers that invoke it without
// going through app startup; that in-goroutine call cannot provide the
// synchronous guarantee described above.
func ArmInit() {
	initMu.Lock()
	initStarted = true
	initMu.Unlock()
}

// ResetInitForTest resets the package-level MCP init state to the
// pre-initialised condition. It is intended exclusively for use in tests that
// need to call ArmInit() in isolation without carrying over state from
// previous tests or from the test binary's init path. Call it via t.Cleanup
// so that state is restored even if the test fails.
//
// This function is NOT safe to call concurrently with ArmInit, Initialize, or
// WaitForInit.
func ResetInitForTest() {
	initMu.Lock()
	initStarted = false
	startupSnapshot = nil
	connecting.Reset(map[string]struct{}{})
	initOnce = sync.Once{}
	initDone = make(chan struct{})
	initMu.Unlock()
}

// renewLock returns the per-server mutex used to serialize session renewals,
// creating it on first use.
func renewLock(name string) *sync.Mutex {
	renewMusMu.Lock()
	defer renewMusMu.Unlock()
	mu, ok := renewMus[name]
	if !ok {
		mu = &sync.Mutex{}
		renewMus[name] = mu
	}
	return mu
}

// State represents the current state of an MCP client.
type State int

const (
	StateDisabled State = iota
	StateStarting
	StateConnected
	StateError
	StateDeferred
)

func (s State) String() string {
	switch s {
	case StateDisabled:
		return "disabled"
	case StateStarting:
		return "starting"
	case StateConnected:
		return "connected"
	case StateError:
		return "error"
	case StateDeferred:
		return "deferred"
	default:
		return "unknown"
	}
}

// EventType represents the type of MCP event.
type EventType uint

const (
	EventStateChanged EventType = iota
	EventToolsListChanged
	EventPromptsListChanged
	EventResourcesListChanged
	EventNeedsAuth
)

// Event represents an event in the MCP system.
type Event struct {
	Type   EventType
	Name   string
	State  State
	Error  error
	Counts Counts
}

// Counts number of available tools, prompts, etc.
type Counts struct {
	Tools     int
	Prompts   int
	Resources int
}

// ClientInfo holds information about an MCP client's state.
type ClientInfo struct {
	Name        string
	State       State
	Error       error
	Client      *ClientSession
	Counts      Counts
	ConnectedAt time.Time
	// NeedsAuth is true when State is StateError and the error indicates
	// the server's OAuth token must be refreshed by the user.
	NeedsAuth bool `json:"needs_auth"`
}

// SubscribeEvents returns a channel for MCP events.
// TapEvents taps every MCP event as it is published; see
// [pubsub.Broker.Tap].
func TapEvents(fn func(pubsub.Event[Event])) {
	broker.Tap(fn)
}

func SubscribeEvents(ctx context.Context) <-chan pubsub.Event[Event] {
	return broker.Subscribe(ctx)
}

// GetStates returns the current state of all MCP clients.
func GetStates() map[string]ClientInfo {
	return states.Copy()
}

// GetState returns the state of a specific MCP client.
func GetState(name string) (ClientInfo, bool) {
	return states.Get(name)
}

// Close closes all MCP clients. This should be called during application shutdown.
func Close(ctx context.Context) error {
	var wg sync.WaitGroup
	for name, session := range sessions.Seq2() {
		wg.Go(func() {
			done := make(chan error, 1)
			go func() {
				done <- session.Close()
			}()
			select {
			case err := <-done:
				if err != nil &&
					!errors.Is(err, io.EOF) &&
					!errors.Is(err, context.Canceled) &&
					err.Error() != "signal: killed" {
					slog.Warn("Failed to shutdown MCP client", "name", name, "error", err)
				}
			case <-ctx.Done():
			}
		})
	}
	wg.Wait()
	broker.Shutdown()
	return nil
}

// Initialize initializes MCP clients based on the provided configuration.
func Initialize(ctx context.Context, permissions permission.Service, cfg *config.ConfigStore, queries db.Querier) {
	ArmInit()
	dbQueries = queries
	setSessionParentCtx(ctx)
	slog.Info("Initializing MCP clients")
	start := time.Now()
	var wg sync.WaitGroup
	// Initialize states for all configured MCPs. A copy of the map feeds
	// the startup snapshot, so a config write mid-init can't skew it.
	mcps := maps.Clone(cfg.Config().MCP)
	for name, m := range mcps {
		if m.Disabled {
			updateState(name, StateDisabled, nil, nil, Counts{})
			slog.Debug("Skipping disabled MCP", "name", name)
			continue
		}

		// Lazy servers are seeded as deferred and skip the connect loop.
		// They connect on first use via ConnectDeferred.
		if m.IsLazy() {
			updateState(name, StateDeferred, nil, nil, Counts{})
			slog.Debug("Deferring lazy MCP connection", "name", name)
			continue
		}

		// Set initial starting state.
		wg.Add(1)
		go func(name string, m config.MCPConfig) {
			defer func() {
				wg.Done()
				if r := recover(); r != nil {
					var err error
					switch v := r.(type) {
					case error:
						err = v
					case string:
						err = fmt.Errorf("panic: %s", v)
					default:
						err = fmt.Errorf("panic: %v", v)
					}
					updateState(name, StateError, err, nil, Counts{})
					slog.Error("Panic in MCP client initialization", "error", err, "name", name)
				}
			}()

			start := time.Now()
			err := initClient(ctx, cfg, name, m, cfg.Resolver(), queries)
			slog.Debug("MCP client initialization finished",
				"name", name,
				"duration", time.Since(start).Truncate(time.Millisecond).String(),
				"error", err,
			)
		}(name, m)
	}
	wg.Wait()
	recordSnapshot(mcps)
	initOnce.Do(func() { close(initDone) })
	// The first prompt waits for this to finish, so the total is the floor
	// on its latency. Lazy servers are excluded; they connect on demand.
	slog.Debug("Finished initializing MCP clients", "duration", time.Since(start).Truncate(time.Millisecond).String())
}

// WaitForInit blocks until MCP initialization is complete, i.e. until
// Initialize has finished and closed initDone. If initialization was never
// armed (ArmInit was not called, e.g. a coordinator built outside app
// startup), there is nothing to wait for and this returns nil immediately
// rather than blocking until ctx is cancelled.
func WaitForInit(ctx context.Context) error {
	initMu.Lock()
	started := initStarted
	initMu.Unlock()
	if !started {
		return nil
	}
	select {
	case <-initDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// InitializeSingle initializes a single MCP client by name. If queries
// is nil, the queries provided to Initialize are used so that OAuth
// tokens remain available when re-enabling a client at runtime.
func InitializeSingle(ctx context.Context, name string, cfg *config.ConfigStore, queries db.Querier) error {
	if queries == nil {
		queries = dbQueries
	}
	m, exists := cfg.Config().MCP[name]
	if !exists {
		return fmt.Errorf("mcp '%s' not found in configuration", name)
	}

	if m.Disabled {
		updateState(name, StateDisabled, nil, nil, Counts{})
		slog.Debug("Skipping disabled MCP", "name", name)
		return nil
	}

	return initClient(ctx, cfg, name, m, cfg.Resolver(), queries)
}

// ErrAlreadyConnecting is returned by ConnectDeferred when another
// goroutine has already started connecting the same server.
var ErrAlreadyConnecting = errors.New("connection already in progress")

// ConnectDeferred connects a deferred (lazy, never-connected) MCP server.
// The connection runs under the package's long-lived session parent
// context (see sessionParentCtx) with the handshake bounded by ConnectTimeout
// inside createSession; the caller's ctx only gates starting the attempt.
// One automatic retry is performed for transient failures (timeout,
// connection refused). Auth failures are not retried.
//
// The function serializes concurrent callers per server via renewLock and
// atomically transitions StateDeferred→StateStarting before connecting.
// A second caller arriving while a connection is in progress receives
// ErrAlreadyConnecting.
func ConnectDeferred(ctx context.Context, name string, cfg *config.ConfigStore) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, ok := GetState(name)
	if !ok {
		return fmt.Errorf("mcp '%s' not found in state registry", name)
	}
	if info.State != StateDeferred {
		// Already connected, connecting, or errored — nothing to do.
		if info.State == StateStarting {
			return ErrAlreadyConnecting
		}
		return nil
	}

	// Serialize per server so only one goroutine connects.
	mu := renewLock(name)
	mu.Lock()
	defer mu.Unlock()

	// Re-check under the lock: another goroutine may have won the race.
	info, ok = GetState(name)
	if !ok {
		return fmt.Errorf("mcp '%s' not found in state registry", name)
	}
	if info.State != StateDeferred {
		if info.State == StateStarting {
			return ErrAlreadyConnecting
		}
		return nil
	}

	// Atomically mark as starting so concurrent callers see the
	// transition and return ErrAlreadyConnecting. connecting spans the
	// retry too, so WaitSettled doesn't wake on the error a transient
	// first failure publishes before the retry.
	connecting.Set(name, struct{}{})
	defer clearConnecting(name)
	updateState(name, StateStarting, nil, nil, Counts{})

	attempt := func() error {
		// Connect under the long-lived session parent context, NOT the
		// caller's ctx: createSession derives the session (and its stdio
		// subprocess's process group) from this context, so a
		// request-scoped or timeout-wrapped context would kill the server
		// as soon as the enable call returns. The handshake itself is
		// already bounded inside createSession by ConnectTimeout.
		return InitializeSingle(sessionParent(), name, cfg, nil)
	}

	err := attempt()
	if err == nil {
		return nil
	}
	if !isTransientError(err) {
		// Auth/permanent errors (including ErrNeedsAuth) are
		// non-transient and intentionally leave the server in
		// StateError for the palette to act on.
		return err
	}
	slog.Info("Retrying transient MCP connect failure", "name", name, "error", err)
	retryErr := attempt()
	if retryErr == nil {
		return nil
	}
	if isTransientError(retryErr) {
		// Both attempts failed transiently. Reset to StateDeferred so a
		// later use re-enters the deferred branch rather than being
		// permanently locked out in StateError.
		updateState(name, StateDeferred, nil, nil, Counts{})
	}
	return retryErr
}

// isTransientError classifies an error as transient (worth retrying).
// Timeouts and connection-refused errors are transient; auth errors are
// not.
func isTransientError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := err.Error()
	if strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "connect: connection reset") ||
		strings.Contains(msg, "i/o timeout") {
		return true
	}
	return false
}

// initClient initializes a single MCP client with the given configuration.
func initClient(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, resolver config.VariableResolver, queries db.Querier) error {
	// Set initial starting state.
	updateState(name, StateStarting, nil, nil, Counts{})

	if err := preflightOAuth(ctx, name, m, queries); err != nil {
		updateState(name, StateError, err, nil, Counts{})
		return err
	}

	// newSession handles its own timeout internally.
	session, err := newSession(ctx, name, m, resolver, queries)
	if err != nil {
		err = classifyConnectError(ctx, err, name, m, resolver, queries)
		updateState(name, StateError, err, nil, Counts{})
		return err
	}

	toolCount, err := registerSessionTools(ctx, cfg, name, session)
	if err != nil {
		slog.Error("Error listing tools", "error", err)
		updateState(name, StateError, err, nil, Counts{})
		closeSession(name, session)
		return err
	}

	prompts, err := getPrompts(ctx, session)
	if err != nil {
		slog.Error("Error listing prompts", "error", err)
		updateState(name, StateError, err, nil, Counts{})
		closeSession(name, session)
		return err
	}

	updatePrompts(name, prompts)
	sessions.Set(name, session)

	updateState(name, StateConnected, nil, session, Counts{
		Tools:   toolCount,
		Prompts: len(prompts),
	})

	return nil
}

// DisableSingle disables and closes a single MCP client by name.
func DisableSingle(cfg *config.ConfigStore, name string) error {
	if session, ok := sessions.Take(name); ok {
		closeSession(name, session)
	}

	// Clear tools, prompts, and resources for this MCP.
	updateTools(cfg, name, nil)
	updatePrompts(name, nil)
	updateResources(name, nil)

	// Update state to disabled.
	updateState(name, StateDisabled, nil, nil, Counts{})

	slog.Info("Disabled mcp client", "name", name)
	return nil
}

func getOrRenewClient(ctx context.Context, cfg *config.ConfigStore, name string) (*ClientSession, error) {
	m := cfg.Config().MCP[name]
	timeout := ConnectTimeout(m)

	// Fast path: reuse a healthy session without taking the renewal lock.
	// NOTE: A concurrent locked renewal may close this session between the
	// ping succeeding and the caller using it. That is a deliberate tradeoff
	// inherited from upstream: the window is narrow, the caller's tool call
	// fails transiently at worst, and skipping the lock on every healthy
	// call avoids contention under parallel tool use.
	if sess, ok := sessions.Get(name); ok {
		if err := pingSession(ctx, sess, timeout); err == nil {
			return sess, nil
		}
	}

	// Serialize renewals per server. Two concurrent tool calls can both
	// observe a dead session and race to rebuild it: one may close the
	// session the other just registered, or overwrite and leak a live
	// replacement. Under this lock only the first arrival rebuilds; later
	// arrivals re-check and reuse the healthy result.
	mu := renewLock(name)
	mu.Lock()
	defer mu.Unlock()

	// Under the lock the map is stable: any in-flight renewal has finished and
	// either re-registered its session or failed and left none. A renewal
	// removes the session transiently (StateError takes it before rebuilding),
	// so this check must happen here rather than before the lock — otherwise a
	// caller arriving mid-renewal sees no session and wrongly reports the
	// server unavailable.
	sess, ok := sessions.Get(name)
	if !ok {
		return nil, fmt.Errorf("mcp '%s' not available", name)
	}

	// A concurrent goroutine may have already renewed the session while we
	// waited for the lock. Reuse it if it is now healthy.
	pingErr := pingSession(ctx, sess, timeout)
	if pingErr == nil {
		return sess, nil
	}

	state, _ := states.Get(name)
	// StateError closes the dead session and clears its tools, prompts, and
	// resources from the registry. Report the failure against the exact
	// session that failed the ping so only that session is torn down.
	updateState(name, StateError, maybeTimeoutErr(pingErr, timeout), sess, state.Counts)

	newSess, err := newSession(ctx, name, m, cfg.Resolver(), dbQueries)
	if err != nil {
		return nil, err
	}

	// StateError cleared this server's tools, prompts, and resources from the
	// registry. Re-list and re-register them all on the fresh session and
	// recompute the counts from what actually registered; otherwise the agent
	// reconnects but the registries stay empty (the next tool call fails with
	// "tool not found") while the reported counts still advertise capabilities
	// that are no longer there.
	var counts Counts
	counts.Tools, err = registerSessionTools(ctx, cfg, name, newSess)
	if err != nil {
		updateState(name, StateError, err, nil, Counts{})
		closeSession(name, newSess)
		return nil, err
	}

	prompts, err := getPrompts(ctx, newSess)
	if err != nil {
		updateState(name, StateError, err, nil, Counts{})
		closeSession(name, newSess)
		return nil, err
	}
	updatePrompts(name, prompts)
	counts.Prompts = len(prompts)

	resources, err := getResources(ctx, newSess)
	if err != nil {
		updateState(name, StateError, err, nil, Counts{})
		closeSession(name, newSess)
		return nil, err
	}
	counts.Resources = updateResources(name, resources)

	sessions.Set(name, newSess)
	updateState(name, StateConnected, nil, newSess, counts)
	return newSess, nil
}

// pingSession pings a session with the server's configured timeout.
func pingSession(ctx context.Context, s *ClientSession, timeout time.Duration) error {
	pingCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := s.Ping(pingCtx, pingParams(s))
	// MethodNotFound means the server answered; it just doesn't implement ping.
	var wireErr *jsonrpc.Error
	if errors.As(err, &wireErr) && wireErr.Code == jsonrpc.CodeMethodNotFound {
		return nil
	}
	return err
}

// statelessProtocolVersion is the first MCP protocol revision (SEP-2575)
// that requires per-request _meta on every call.
const statelessProtocolVersion = "2026-07-28"

// pingParams adds the SEP-2575 per-request _meta to a ping on a session that
// negotiated the stateless protocol. go-sdk v1.8.0 adds it to list and call
// requests but not to Ping, so servers reject a bare ping with -32602 and the
// healthy session would be torn down and rebuilt on every tool call. Ping
// carries no capability-dependent behaviour, so empty client capabilities
// satisfy the required field.
func pingParams(s *ClientSession) *mcp.PingParams {
	res := s.InitializeResult()
	if res == nil || res.ProtocolVersion < statelessProtocolVersion {
		return nil
	}
	return &mcp.PingParams{Meta: mcp.Meta{
		mcp.MetaKeyProtocolVersion:    res.ProtocolVersion,
		mcp.MetaKeyClientCapabilities: map[string]any{},
	}}
}

// closeSession closes an MCP session, logging only unexpected errors. EOF,
// context cancellation, and a killed child are the ordinary result of tearing
// a session down and are not worth surfacing.
func closeSession(name string, s *ClientSession) {
	if err := s.Close(); err != nil &&
		!errors.Is(err, io.EOF) &&
		!errors.Is(err, context.Canceled) &&
		err.Error() != "signal: killed" {
		slog.Warn("Error closing MCP session", "name", name, "error", err)
	}
}

// updateState updates the state of an MCP client and publishes an event.
func updateState(name string, state State, err error, client *ClientSession, counts Counts) {
	info := ClientInfo{
		Name:      name,
		State:     state,
		Error:     err,
		Client:    client,
		Counts:    counts,
		NeedsAuth: state == StateError && NeedsAuth(err),
	}
	switch state {
	case StateConnected:
		info.ConnectedAt = time.Now()
	case StateError:
		// A session that has errored is dead to us: close it so the child
		// process and its stdio pipes are released, and clear its registry
		// entries so the agent stops advertising capabilities it can no
		// longer call (without that, anvil_info / the MCP palette and the
		// tool list handed to the LLM diverge). Crucially, close exactly the
		// session that errored (the client argument): if the registry
		// already holds a DIFFERENT session — a newer, healthy one another
		// path installed — leave it and its registrations alone. Closing
		// "whatever is in the map" here let a stale error transition (e.g. a
		// refresh that raced a renewal) tear down the healthy replacement.
		switch {
		case client != nil:
			if cur, ok := sessions.Get(name); ok && cur == client {
				sessions.Del(name)
				allTools.Del(name)
				allPrompts.Del(name)
				allResources.Del(name)
			}
			closeSession(name, client)
		default:
			// No specific session errored (e.g. connect itself failed);
			// anything still registered under this name is unusable.
			if old, ok := sessions.Take(name); ok {
				closeSession(name, old)
			}
			allTools.Del(name)
			allPrompts.Del(name)
			allResources.Del(name)
		}
		// Never publish a dead session on the state.
		info.Client = nil
	}
	states.Set(name, info)

	// Publish state change event.
	broker.Publish(pubsub.UpdatedEvent, Event{
		Type:   EventStateChanged,
		Name:   name,
		State:  state,
		Error:  err,
		Counts: counts,
	})

	// Publish a dedicated auth event so the UI can surface a toast
	// without parsing the state change. Deduplicated per server so
	// N failed catalogue calls in one turn produce one notification.
	if state == StateError && NeedsAuth(err) {
		if shouldNotifyAuth(name) {
			broker.Publish(pubsub.UpdatedEvent, Event{
				Type:  EventNeedsAuth,
				Name:  name,
				State: state,
				Error: err,
			})
		}
	}
}

// AuthNotifyDedup is the minimum interval between EventNeedsAuth
// notifications for the same server. Exported as a package var so
// tests can shorten it.
var AuthNotifyDedup = 60 * time.Second

// shouldNotifyAuth returns true if an EventNeedsAuth should be
// published for the named server, applying the dedup window.
// The check-and-update is serialised by authNotifyMu so two
// concurrent callers cannot both pass the window check.
func shouldNotifyAuth(name string) bool {
	authNotifyMu.Lock()
	defer authNotifyMu.Unlock()

	now := time.Now()
	if last, ok := authNotifyTimes.Get(name); ok {
		if now.Sub(last) < AuthNotifyDedup {
			return false
		}
	}
	authNotifyTimes.Set(name, now)
	return true
}

func createSession(ctx context.Context, name string, m config.MCPConfig, resolver config.VariableResolver, queries db.Querier) (*ClientSession, error) {
	timeout := ConnectTimeout(m)
	mcpCtx, cancel := context.WithCancel(ctx)
	cancelTimer := time.AfterFunc(timeout, cancel)

	transport, err := createTransport(mcpCtx, name, m, resolver, queries)
	if err != nil {
		updateState(name, StateError, err, nil, Counts{})
		slog.Error("Error creating MCP client", "error", err, "name", name)
		cancel()
		cancelTimer.Stop()
		return nil, err
	}

	client := mcp.NewClient(
		&mcp.Implementation{
			Name:    "anvil",
			Version: version.Version,
			Title:   "Anvil",
		},
		&mcp.ClientOptions{
			ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
				broker.Publish(pubsub.UpdatedEvent, Event{
					Type: EventToolsListChanged,
					Name: name,
				})
			},
			PromptListChangedHandler: func(context.Context, *mcp.PromptListChangedRequest) {
				broker.Publish(pubsub.UpdatedEvent, Event{
					Type: EventPromptsListChanged,
					Name: name,
				})
			},
			ResourceListChangedHandler: func(context.Context, *mcp.ResourceListChangedRequest) {
				broker.Publish(pubsub.UpdatedEvent, Event{
					Type: EventResourcesListChanged,
					Name: name,
				})
			},
			LoggingMessageHandler: func(ctx context.Context, req *mcp.LoggingMessageRequest) { //nolint:staticcheck
				level := parseLevel(req.Params.Level)
				slog.Log(ctx, level, "MCP log", "name", name, "logger", req.Params.Logger, "data", req.Params.Data)
			},
		},
	)

	session, err := client.Connect(mcpCtx, transport, nil)
	if err != nil {
		err = maybeStdioErr(err, transport)
		updateState(name, StateError, maybeTimeoutErr(err, timeout), nil, Counts{})
		slog.Error("MCP client failed to initialize", "error", err, "name", name)
		cancel()
		cancelTimer.Stop()
		return nil, err
	}

	cancelTimer.Stop()
	slog.Debug("MCP client initialized", "name", name)
	return &ClientSession{session, cancel}, nil
}

// maybeStdioErr if a stdio mcp prints an error in non-json format, it'll fail
// to parse, and the cli will then close it, causing the EOF error.
// so, if we got an EOF err, and the transport is STDIO, we try to exec it
// again with a timeout and collect the output so we can add details to the
// error.
// this happens particularly when starting things with npx, e.g. if node can't
// be found or some other error like that.
func maybeStdioErr(err error, transport mcp.Transport) error {
	if !errors.Is(err, io.EOF) {
		return err
	}
	ct, ok := transport.(*mcp.CommandTransport)
	if !ok {
		return err
	}
	if err2 := stdioCheck(ct.Command); err2 != nil {
		err = errors.Join(err, err2)
	}
	return err
}

func maybeTimeoutErr(err error, timeout time.Duration) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("timed out after %s", timeout)
	}
	return err
}

func createTransport(ctx context.Context, name string, m config.MCPConfig, resolver config.VariableResolver, queries db.Querier) (mcp.Transport, error) {
	switch m.Type {
	case config.MCPStdio:
		command, err := resolver.ResolveValue(m.Command)
		if err != nil {
			return nil, fmt.Errorf("invalid mcp command: %w", err)
		}
		if strings.TrimSpace(command) == "" {
			return nil, fmt.Errorf("mcp stdio config requires a non-empty 'command' field")
		}
		args, err := m.ResolvedArgs(resolver)
		if err != nil {
			return nil, err
		}
		envs, err := m.ResolvedEnv(resolver)
		if err != nil {
			return nil, err
		}
		secretDetector.Load().AddKnown(ServerSecrets(name, nil, envs, "")...)
		cmd := exec.CommandContext(ctx, home.Long(command), args...)
		cmd.Env = append(os.Environ(), envs...)
		// Run the child in its own process group and kill the whole group when
		// the session context is cancelled. A stdio server often spawns its own
		// children (signal-mcp launches signal-cli); os/exec's default
		// cancellation kills only the direct child, orphaning the rest with
		// PPID 1 — production accumulated 15+ such zombies over two days.
		configureStdioProcess(cmd)
		return &mcp.CommandTransport{
			Command: cmd,
		}, nil
	case config.MCPHttp:
		url, err := m.ResolvedURL(resolver)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(url) == "" {
			return nil, fmt.Errorf("mcp http config requires a non-empty 'url' field")
		}
		headers, err := m.ResolvedHeaders(resolver)
		if err != nil {
			return nil, err
		}
		secretDetector.Load().AddKnown(ServerSecrets(name, headers, nil, "")...)
		client := &http.Client{
			Transport: &headerRoundTripper{
				headers: headers,
			},
		}
		transport := &mcp.StreamableClientTransport{
			Endpoint:   url,
			HTTPClient: client,
		}
		if m.Auth == config.MCPAuthOAuth && queries != nil {
			transport.OAuthHandler = NewStoredTokenHandler(name, queries)
		}
		return transport, nil
	case config.MCPSSE:
		url, err := m.ResolvedURL(resolver)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(url) == "" {
			return nil, fmt.Errorf("mcp sse config requires a non-empty 'url' field")
		}
		headers, err := m.ResolvedHeaders(resolver)
		if err != nil {
			return nil, err
		}
		secretDetector.Load().AddKnown(ServerSecrets(name, headers, nil, "")...)
		var rt http.RoundTripper
		if m.Auth == config.MCPAuthOAuth && queries != nil {
			rt = &oauthRoundTripper{
				serverName: name,
				queries:    queries,
				headers:    headers,
			}
		} else {
			rt = &headerRoundTripper{headers: headers}
		}
		client := &http.Client{
			Transport: rt,
		}
		return &mcp.SSEClientTransport{
			Endpoint:   url,
			HTTPClient: client,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported mcp type: %s", m.Type)
	}
}

type headerRoundTripper struct {
	headers map[string]string
}

func (rt headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for k, v := range rt.headers {
		req.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// ConnectTimeout is how long a connection to the server may take: its
// configured timeout, or the default for its transport.
func ConnectTimeout(m config.MCPConfig) time.Duration {
	if m.Timeout > 0 {
		return time.Duration(m.Timeout) * time.Second
	}
	// OAuth flows require user interaction in a browser, so use a
	// generous default to avoid timing out mid-auth.
	if m.Auth == config.MCPAuthOAuth {
		return 30 * time.Second
	}
	return 10 * time.Second
}

func stdioCheck(old *exec.Cmd) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	// old.Args includes argv0 as the first element; exec.CommandContext
	// prepends old.Path as argv0, so we must skip it to avoid duplication
	// (e.g. "npx npx -y pkg" instead of "npx -y pkg").
	args := old.Args
	if len(args) > 0 {
		args = args[1:]
	}
	cmd := exec.CommandContext(ctx, old.Path, args...)
	cmd.Env = old.Env
	out, err := cmd.CombinedOutput()
	if err == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil
	}
	return fmt.Errorf("%w: %s", err, string(out))
}
