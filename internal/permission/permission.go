package permission

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/permission/match"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/google/uuid"
)

// hookApprovalKey is the unexported context key used to mark a tool call as
// pre-approved by a PreToolUse hook. The value is the tool call ID so an
// approval can't be reused across calls that happen to share a context.
type hookApprovalKey struct{}

// WithHookApproval returns a context that marks the given tool call ID as
// pre-approved by a hook. When the permission service sees a matching
// request it short-circuits the normal prompt and grants immediately.
func WithHookApproval(ctx context.Context, toolCallID string) context.Context {
	return context.WithValue(ctx, hookApprovalKey{}, toolCallID)
}

// hookApproved reports whether the context carries a hook approval for the
// given tool call ID.
func hookApproved(ctx context.Context, toolCallID string) bool {
	if toolCallID == "" {
		return false
	}
	v, _ := ctx.Value(hookApprovalKey{}).(string)
	return v == toolCallID
}

type promptObserverKey struct{}

type promptObserver struct {
	toolCallID string
	observe    func(at time.Time)
}

// WithPromptObserver returns a context whose permission request for the
// given tool call calls observe when a human prompt for it closes, by a
// grant, a deny or cancellation, before Request returns. Requests settled
// without a prompt (rules, hooks, the bouncer, yolo) never call it.
func WithPromptObserver(ctx context.Context, toolCallID string, observe func(at time.Time)) context.Context {
	return context.WithValue(ctx, promptObserverKey{}, promptObserver{toolCallID: toolCallID, observe: observe})
}

// notifyPromptClosed calls the context's prompt observer if it watches the
// given tool call.
func notifyPromptClosed(ctx context.Context, toolCallID string, at time.Time) {
	o, ok := ctx.Value(promptObserverKey{}).(promptObserver)
	if !ok || o.toolCallID != toolCallID {
		return
	}
	o.observe(at)
}

// RequestResult holds the outcome of a permission request.
type RequestResult struct {
	Granted bool
	Reason  string // Non-empty when denied with a reason.
}

type CreatePermissionRequest struct {
	SessionID   string `json:"session_id"`
	ToolCallID  string `json:"tool_call_id"`
	ToolName    string `json:"tool_name"`
	Description string `json:"description"`
	Action      string `json:"action"`
	Params      any    `json:"params"`
	Path        string `json:"path"`
	Input       string `json:"input"` // Matchable input for rule evaluation.
	// InputSegments holds individually-evaluable sub-inputs (e.g. the
	// simple commands within a chained bash command). When non-empty,
	// each segment is evaluated separately and the worst outcome wins.
	InputSegments []string `json:"input_segments,omitempty"`
	// Content is the new file content for edits. It is local-only and
	// never serialised.
	Content string `json:"-"`
	// Diff is the unified diff an edit would apply, so removals are
	// visible alongside Content. It is local-only and never serialised.
	Diff string `json:"-"`
	// ArgsJSON is the raw MCP tool arguments. It is local-only and never
	// serialised.
	ArgsJSON string `json:"-"`
}

// permissionResponse is sent through the pending request channel to convey
// the user's grant/deny decision along with an optional reason.
type permissionResponse struct {
	Granted bool
	Reason  string
}

type PermissionNotification struct {
	ToolCallID string `json:"tool_call_id"`
	// RequestID is the prompt a person answered, if one was, and Client
	// the anvil serve client that answered it, "" for this process's own.
	RequestID string `json:"request_id,omitempty"`
	Client    string `json:"client,omitempty"`
	Granted   bool   `json:"granted"`
	Denied    bool   `json:"denied"`
	Reason    string `json:"reason,omitempty"`
}

type PermissionRequest struct {
	ID          string `json:"id"`
	SessionID   string `json:"session_id"`
	ToolCallID  string `json:"tool_call_id"`
	ToolName    string `json:"tool_name"`
	Description string `json:"description"`
	Action      string `json:"action"`
	Params      any    `json:"params"`
	Path        string `json:"path"`
	Input       string `json:"input"`
	// InputSegments mirrors CreatePermissionRequest.InputSegments so the
	// UI dialog can access the individually-evaluated segments.
	InputSegments []string `json:"input_segments,omitempty"`
	// BouncerNote is a one-line summary of the bouncer's verdict, shown
	// alongside the prompt.
	BouncerNote string `json:"bouncer_note,omitempty"`
	// Bouncer is the structured verdict behind BouncerNote, so the UI
	// can show every axis and highlight the ones that drove the outcome.
	Bouncer *AssessmentSummary `json:"bouncer,omitempty"`
	// Review is the reviewer's second opinion on the bouncer's verdict.
	// It is pending when the prompt is first published and arrives as an
	// update event.
	Review *ReviewSummary `json:"review,omitempty"`
}

// PendingPermission identifies the prompt waiting for a human decision.
type PendingPermission struct {
	ID         string
	SessionID  string
	ToolCallID string
	ToolName   string
}

type Service interface {
	pubsub.Subscriber[PermissionRequest]
	Grant(permission PermissionRequest)
	Deny(permission PermissionRequest, reason string)
	Request(ctx context.Context, opts CreatePermissionRequest) (RequestResult, error)
	AutoApproveSession(sessionID string)
	// InheritAutoApproveSession auto-approves childID when parentID is
	// auto-approved, so a subagent of an unattended run never waits on a
	// prompt nobody can answer.
	InheritAutoApproveSession(parentID, childID string)
	RevokeAutoApproveSession(sessionID string)
	SetYoloLevel(level config.YoloLevel)
	YoloLevel() config.YoloLevel
	SubscribeNotifications(ctx context.Context) <-chan pubsub.Event[PermissionNotification]

	// PendingRequest returns the permission prompt currently waiting for a
	// human decision, if any. Requests are serialised, so at most one is
	// pending at a time.
	PendingRequest() (PendingPermission, bool)

	// GrantSession adds an ephemeral permission rule for this session.
	// The patterns are matched as globs against tool names and inputs.
	// Cannot override config-level deny rules (enforced at evaluation time).
	// Returns an error if a pattern is invalid.
	GrantSession(sessionID, toolPattern, inputPattern string, action config.PermissionAction) error

	// GrantForever writes a permission rule to the config file.
	// scope determines project vs user config.
	GrantForever(toolPattern string, inputPattern string, action config.PermissionAction, scope config.Scope) error

	// BouncerConfigured reports whether a bouncer was wired at startup.
	BouncerConfigured() bool
	// BouncerMode returns the current runtime mode.
	BouncerMode() BouncerMode
	// SetBouncerMode changes the runtime mode. It is a no-op when no
	// bouncer is configured or the mode is unknown.
	SetBouncerMode(mode BouncerMode)

	// SetConfigRules replaces the rules taken from config, such as after
	// config is reloaded from disk.
	SetConfigRules(rules []config.PermissionRule)
	// ResetBouncerCache forgets every cached bouncer allow, such as after
	// the bouncer's thresholds change.
	ResetBouncerCache()
}

// Lock ordering: requestMu is the outermost lock and must not be held
// when acquiring configRulesMu, sessionRulesMu, or activeRequestMu. The
// latter three are independent and never nested. A request's
// pendingReview.mu may be taken while requestMu is held, and nothing is
// acquired under it.
// ModesObservable hears each change to the yolo level or bouncer mode,
// after YoloLevel and BouncerMode return the new value; a nil fn stops
// it.
type ModesObservable interface {
	SetModesObserver(fn func())
}

type permissionService struct {
	*pubsub.Broker[PermissionRequest]

	notificationBroker    *pubsub.Broker[PermissionNotification]
	workingDir            string
	pendingRequests       *csync.Map[string, chan permissionResponse]
	autoApproveSessions   map[string]bool
	autoApproveSessionsMu sync.RWMutex
	yoloLevel             atomic.Int32
	configRules           []config.PermissionRule
	configRulesMu         sync.RWMutex
	sessionRules          map[string][]config.PermissionRule
	sessionRulesMu        sync.RWMutex
	configStore           *config.ConfigStore
	recorder              DecisionRecorder
	bouncer               BouncerOptions
	review                ReviewOptions
	bouncerMode           atomic.Value // BouncerMode.
	// allowCache is swapped rather than cleared so an assessment that was
	// in flight during a reset writes into the orphaned map.
	allowCache atomic.Pointer[csync.Map[string, struct{}]]
	// modesObserver hears each change to the yolo level or bouncer mode,
	// after the new value is readable.
	modesObserver atomic.Pointer[func()]

	// beforePromptLock, when set, runs just before requestMu is acquired.
	// Tests use it as a barrier.
	beforePromptLock func(CreatePermissionRequest)
	// beforeAllowCache, when set, runs just before the allow cache is
	// consulted. Tests use it to change policy at that point.
	beforeAllowCache func(CreatePermissionRequest)

	// requestMu makes sure we only process one request at a time.
	requestMu       sync.Mutex
	activeRequest   *PermissionRequest
	activeRequestMu sync.Mutex
}

// Answerer resolves a pending prompt for whichever client answers first.
type Answerer interface {
	Answer(id, client string, granted bool, reason string) bool
}

// Answer resolves the pending prompt id, if it is still the pending one,
// and reports whether this answer won. Several clients may answer the same
// prompt; only the first takes effect. The prompt stops being pending and
// its requester gets the answer before the resolution is published.
func (s *permissionService) Answer(id, client string, granted bool, reason string) bool {
	s.activeRequestMu.Lock()
	if s.activeRequest == nil || s.activeRequest.ID != id {
		s.activeRequestMu.Unlock()
		return false
	}
	req := *s.activeRequest
	s.activeRequest = nil
	s.activeRequestMu.Unlock()

	if respCh, ok := s.pendingRequests.Get(id); ok {
		respCh <- permissionResponse{Granted: granted, Reason: reason}
	}
	s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
		ToolCallID: req.ToolCallID,
		RequestID:  req.ID,
		Client:     client,
		Granted:    granted,
		Denied:     !granted,
		Reason:     reason,
	})
	return true
}

func (s *permissionService) Grant(permission PermissionRequest) {
	s.Answer(permission.ID, "", true, "")
}

func (s *permissionService) Deny(permission PermissionRequest, reason string) {
	s.Answer(permission.ID, "", false, reason)
}

func (s *permissionService) Request(ctx context.Context, opts CreatePermissionRequest) (RequestResult, error) {
	// YoloFull bypasses all checks.
	if config.YoloLevel(s.yoloLevel.Load()) == config.YoloFull {
		s.record(opts, DecisionSourceYolo, VerdictAllow, "", nil)
		return RequestResult{Granted: true}, nil
	}

	// A PreToolUse hook that returned decision=allow stamps the context
	// with the tool call ID. Treat that as a pre-approval and skip the
	// prompt entirely. We still publish a granted notification so the UI
	// and audit subscribers see the outcome.
	if hookApproved(ctx, opts.ToolCallID) {
		return s.finish(opts, DecisionSourceHook, VerdictAllow, "", nil, ""), nil
	}

	// Tell the UI that a permission was requested.
	s.notificationBroker.Publish(pubsub.CreatedEvent, PermissionNotification{
		ToolCallID: opts.ToolCallID,
	})

	p := s.evaluatePolicy(opts)
	if p.resolved {
		return s.finishPolicy(opts, p, nil), nil
	}

	r := &inflightRequest{perm: PermissionRequest{
		ID:            uuid.New().String(),
		Path:          s.requestDir(opts.Path),
		SessionID:     opts.SessionID,
		ToolCallID:    opts.ToolCallID,
		ToolName:      opts.ToolName,
		Description:   opts.Description,
		Action:        opts.Action,
		Params:        opts.Params,
		Input:         opts.Input,
		InputSegments: opts.InputSegments,
	}}

	// The bouncer runs without requestMu so concurrent requests are
	// classified in parallel rather than queued behind a human prompt.
	if s.shouldAssess(p) {
		res, decided, err := s.consultBouncer(ctx, opts, r)
		if decided {
			return res, err
		}
	}
	return s.promptHuman(ctx, opts, r)
}

// inflightRequest is the state of a request the policy layers left
// unresolved, carried from the bouncer to the human prompt.
type inflightRequest struct {
	perm PermissionRequest
	// details is the bouncer's assessment, recorded with the decision.
	details json.RawMessage
	// bouncerDenied marks a request the enforcing bouncer would have
	// blocked. It goes to the human as a deny prompt instead, and yolo
	// never approves it.
	bouncerDenied bool
	denyReason    string
	review        *pendingReview
}

// consultBouncer asks the bouncer about r. It reports decided when the
// bouncer, a rule added during the call, or yolo settles the request
// without a prompt.
func (s *permissionService) consultBouncer(ctx context.Context, opts CreatePermissionRequest, r *inflightRequest) (RequestResult, bool, error) {
	key := allowCacheKey(opts)
	cache := s.allowCache.Load()
	if s.currentBouncerMode() == BouncerEnforce {
		if s.beforeAllowCache != nil {
			s.beforeAllowCache(opts)
		}
		if _, ok := cache.Get(key); ok {
			// A rule added since the cached allow wins over it.
			if p2 := s.evaluatePolicy(opts); p2.resolved {
				return s.finishPolicy(opts, p2, nil), true, nil
			}
			slog.Debug("Bouncer allow cache hit", "tool", opts.ToolName)
			return s.finish(opts, DecisionSourceBouncer, VerdictAllow, "", cachedAllowRecord(), ""), true, nil
		}
	}

	a, failed := s.assess(ctx, opts)
	mode := s.currentBouncerMode()
	r.details = withAssessmentMode(a.Details, mode)
	if ctx.Err() != nil {
		s.record(opts, DecisionSourceHuman, VerdictCancelled, "", r.details)
		return RequestResult{}, true, ctx.Err()
	}

	// Commit boundary 1: rules may have changed during the call.
	p2 := s.evaluatePolicy(opts)
	if p2.resolved {
		return s.finishPolicy(opts, p2, r.details), true, nil
	}

	if mode == BouncerEnforce {
		switch a.Outcome {
		case AssessAllow:
			cache.Set(key, struct{}{})
			return s.finish(opts, DecisionSourceBouncer, VerdictAllow, "", r.details, ""), true, nil
		case AssessDeny:
			r.bouncerDenied = true
			r.denyReason = a.Reason
		}
	}
	// Yolo approves whatever the bouncer didn't decide, including
	// skips and errors, exactly as it would without a bouncer.
	if p2.yolo && !r.bouncerDenied {
		return s.finish(opts, DecisionSourceYolo, VerdictAllow, "", r.details, ""), true, nil
	}
	if mode != BouncerOff {
		r.perm.Bouncer = assessmentSummary(a, r.details, failed, mode)
		r.perm.BouncerNote = r.perm.Bouncer.Note()
		if s.shouldReview(r.perm.Bouncer) {
			r.review = s.startReview(ctx, opts, r.perm.Bouncer, r.details)
		}
	}
	return RequestResult{}, false, nil
}

// promptHuman waits for the prompt slot, then asks the human about r
// unless a grant, rule, or yolo settles the request first.
func (s *permissionService) promptHuman(ctx context.Context, opts CreatePermissionRequest, r *inflightRequest) (RequestResult, error) {
	if s.beforePromptLock != nil {
		s.beforePromptLock(opts)
	}
	s.requestMu.Lock()
	defer s.requestMu.Unlock()

	if ctx.Err() != nil {
		r.review.stop()
		s.recordReviewed(opts, VerdictCancelled, r.details, r.review)
		return RequestResult{}, ctx.Err()
	}

	// Commit boundary 2: a sibling prompt may have added a grant or rule
	// while this request waited for the prompt slot.
	// Requests resolved here never reach the human, so their review has
	// nothing to be compared with and is dropped.
	if p3 := s.evaluatePolicy(opts); p3.resolved {
		r.review.stop()
		return s.finishPolicy(opts, p3, r.details), nil
	} else if p3.yolo && !r.bouncerDenied {
		// The bouncer was switched on after this request skipped it;
		// yolo never prompts.
		r.review.stop()
		return s.finish(opts, DecisionSourceYolo, VerdictAllow, "", r.details, ""), nil
	}

	s.activeRequestMu.Lock()
	s.activeRequest = &r.perm
	s.activeRequestMu.Unlock()

	respCh := make(chan permissionResponse, 1)
	s.pendingRequests.Set(r.perm.ID, respCh)
	defer s.pendingRequests.Del(r.perm.ID)

	// Publish the request.
	s.publishWithReview(&r.perm, r.review)

	select {
	case <-ctx.Done():
		notifyPromptClosed(ctx, opts.ToolCallID, time.Now())
		s.activeRequestMu.Lock()
		if s.activeRequest != nil && s.activeRequest.ID == r.perm.ID {
			s.activeRequest = nil
		}
		s.activeRequestMu.Unlock()
		r.review.stop()
		s.recordReviewed(opts, VerdictCancelled, r.details, r.review)
		return RequestResult{}, ctx.Err()
	case resp := <-respCh:
		notifyPromptClosed(ctx, opts.ToolCallID, time.Now())
		verdict := VerdictDeny
		if resp.Granted {
			verdict = VerdictAllow
		}
		s.recordReviewed(opts, verdict, r.details, r.review)
		reason := resp.Reason
		if !resp.Granted && r.bouncerDenied && reason == "" {
			reason = "the user confirmed the permission bouncer's block (" + r.denyReason + "). Do not retry this or work around it; tell the user what you were trying to do."
		}
		return RequestResult{Granted: resp.Granted, Reason: reason}, nil
	}
}

// policyResult is the outcome of the deterministic policy layers.
type policyResult struct {
	resolved    bool
	source      DecisionSource
	verdict     Verdict
	matchedRule string
	reason      string
	isDefault   bool // Unresolved because no rule matched.
	// yolo marks an ask that yolo-standard would approve, deferred so the
	// bouncer decides first. Yolo approves it if the bouncer escalates.
	yolo bool
}

// evaluatePolicy applies session auto-approval, config and session rules,
// and yolo-standard promotion. It reads fresh snapshots on every call so it
// can be re-run at each commit boundary.
func (s *permissionService) evaluatePolicy(opts CreatePermissionRequest) policyResult {
	s.autoApproveSessionsMu.RLock()
	autoApprove := s.autoApproveSessions[opts.SessionID]
	s.autoApproveSessionsMu.RUnlock()

	if autoApprove {
		return policyResult{resolved: true, source: DecisionSourceAutoSession, verdict: VerdictAllow}
	}

	// Evaluate rules. Clone the slices so a concurrent GrantForever or
	// GrantSession upsert (which mutates elements in place) cannot race
	// with evaluation after the locks are released.
	s.configRulesMu.RLock()
	configRules := cloneRules(s.configRules)
	s.configRulesMu.RUnlock()

	s.sessionRulesMu.RLock()
	sessionRules := cloneRules(s.sessionRules[opts.SessionID])
	s.sessionRulesMu.RUnlock()

	var result EvaluateResult
	if len(opts.InputSegments) > 0 {
		result = EvaluateAll(opts.ToolName, opts.InputSegments, configRules, sessionRules)
	} else {
		result = Evaluate(opts.ToolName, opts.Input, configRules, sessionRules)
	}

	slog.Debug("Permission evaluation result",
		"tool", opts.ToolName,
		"input", opts.Input,
		"action", result.Action,
		"matched_rule", result.MatchedRule,
		"is_default", result.IsDefault,
	)

	// Apply yolo level: standard promotes ask → allow. When the bouncer
	// would see this request, the promotion is deferred so the bouncer
	// gets the first say: its allow and deny stand, and yolo only
	// approves what it would otherwise escalate to the human.
	action := result.Action
	source := DecisionSourceRule
	if result.FromSession {
		source = DecisionSourceSessionRule
	}
	yoloDeferred := false
	if config.YoloLevel(s.yoloLevel.Load()) == config.YoloStandard && action == config.PermissionAsk {
		if s.shouldAssess(policyResult{isDefault: result.IsDefault}) {
			yoloDeferred = true
		} else {
			action = config.PermissionAllow
			source = DecisionSourceYolo
		}
	}

	switch action {
	case config.PermissionAllow:
		return policyResult{resolved: true, source: source, verdict: VerdictAllow, matchedRule: result.MatchedRule}
	case config.PermissionDeny:
		return policyResult{
			resolved:    true,
			source:      source,
			verdict:     VerdictDeny,
			matchedRule: result.MatchedRule,
			reason:      fmt.Sprintf("denied by rule %q", result.MatchedRule),
		}
	}

	return policyResult{isDefault: result.IsDefault, yolo: yoloDeferred}
}

func (s *permissionService) finishPolicy(opts CreatePermissionRequest, p policyResult, assessment json.RawMessage) RequestResult {
	return s.finish(opts, p.source, p.verdict, p.matchedRule, assessment, p.reason)
}

// requestDir resolves the directory a request applies to, as shown in the
// prompt.
func (s *permissionService) requestDir(path string) string {
	dir := path
	if fileInfo, err := os.Stat(path); err == nil && !fileInfo.IsDir() {
		dir = filepath.Dir(path)
	}
	if dir == "." {
		dir = s.workingDir
	}
	return dir
}

func (s *permissionService) AutoApproveSession(sessionID string) {
	s.autoApproveSessionsMu.Lock()
	s.autoApproveSessions[sessionID] = true
	s.autoApproveSessionsMu.Unlock()
}

func (s *permissionService) InheritAutoApproveSession(parentID, childID string) {
	s.autoApproveSessionsMu.Lock()
	if s.autoApproveSessions[parentID] {
		s.autoApproveSessions[childID] = true
	}
	s.autoApproveSessionsMu.Unlock()
}

// RevokeAutoApproveSession removes the auto-approve entry for the
// given session, allowing it to go through normal permission checks.
func (s *permissionService) RevokeAutoApproveSession(sessionID string) {
	s.autoApproveSessionsMu.Lock()
	delete(s.autoApproveSessions, sessionID)
	s.autoApproveSessionsMu.Unlock()
}

func (s *permissionService) SubscribeNotifications(ctx context.Context) <-chan pubsub.Event[PermissionNotification] {
	return s.notificationBroker.Subscribe(ctx)
}

func (s *permissionService) TapNotifications(fn func(pubsub.Event[PermissionNotification])) {
	s.notificationBroker.Tap(fn)
}

func (s *permissionService) PendingRequest() (PendingPermission, bool) {
	s.activeRequestMu.Lock()
	defer s.activeRequestMu.Unlock()
	if s.activeRequest == nil {
		return PendingPermission{}, false
	}
	// Only fields never written after the request is stored; Review is
	// updated concurrently without this lock.
	return PendingPermission{
		ID:         s.activeRequest.ID,
		SessionID:  s.activeRequest.SessionID,
		ToolCallID: s.activeRequest.ToolCallID,
		ToolName:   s.activeRequest.ToolName,
	}, true
}

func (s *permissionService) SetYoloLevel(level config.YoloLevel) {
	if s.yoloLevel.Swap(int32(level)) != int32(level) {
		s.modesChanged()
	}
}

// SetModesObserver implements ModesObservable.
func (s *permissionService) SetModesObserver(fn func()) {
	if fn == nil {
		s.modesObserver.Store(nil)
		return
	}
	s.modesObserver.Store(&fn)
}

func (s *permissionService) modesChanged() {
	if fn := s.modesObserver.Load(); fn != nil {
		(*fn)()
	}
}

func (s *permissionService) YoloLevel() config.YoloLevel {
	return config.YoloLevel(s.yoloLevel.Load())
}

// GrantSession adds an ephemeral permission rule for this session. The
// patterns are matched as globs against tool names and inputs. Cannot
// override config-level deny rules (enforced at evaluation time).
// Invalid patterns are rejected with an error; they would never match
// and would give a false sense of having been granted.
func (s *permissionService) GrantSession(sessionID, toolPattern, inputPattern string, action config.PermissionAction) error {
	if err := match.Validate(toolPattern); err != nil {
		return fmt.Errorf("invalid tool pattern %q: %w", toolPattern, err)
	}
	if inputPattern != "" {
		if err := match.Validate(inputPattern); err != nil {
			return fmt.Errorf("invalid input pattern %q: %w", inputPattern, err)
		}
	}

	s.sessionRulesMu.Lock()
	s.sessionRules[sessionID] = config.UpsertPermissionRule(s.sessionRules[sessionID], toolPattern, inputPattern, action)
	s.sessionRulesMu.Unlock()
	return nil
}

// GrantForever writes a permission rule to the config file. scope
// determines project vs user config.
func (s *permissionService) GrantForever(toolPattern string, inputPattern string, action config.PermissionAction, scope config.Scope) error {
	if s.configStore == nil {
		return fmt.Errorf("no config store configured")
	}

	if err := s.configStore.SetPermissionRule(scope, toolPattern, inputPattern, action); err != nil {
		return err
	}

	// Upsert the rule into configRules in memory so it takes effect
	// immediately. The ConfigStore's autoReload refreshes the store's
	// own Config but not this service's snapshot, so this is the only
	// path for immediate in-memory effect. Upserting (not appending)
	// keeps the snapshot consistent with the upserted file state.
	s.configRulesMu.Lock()
	s.configRules = config.UpsertPermissionRule(s.configRules, toolPattern, inputPattern, action)
	s.configRulesMu.Unlock()

	return nil
}

// SetConfigRules replaces the config rules with a copy of rules.
func (s *permissionService) SetConfigRules(rules []config.PermissionRule) {
	rules = cloneRules(rules)
	s.configRulesMu.Lock()
	s.configRules = rules
	s.configRulesMu.Unlock()
}

// ResetBouncerCache replaces the allow cache with an empty one.
func (s *permissionService) ResetBouncerCache() {
	s.allowCache.Store(csync.NewMap[string, struct{}]())
}

func cloneRules(rules []config.PermissionRule) []config.PermissionRule {
	cloned := slices.Clone(rules)
	for i := range cloned {
		cloned[i].SubRules = slices.Clone(cloned[i].SubRules)
	}
	return cloned
}

// NewPermissionService creates a new permission service with the given
// config rules.
func NewPermissionService(workingDir string, yoloLevel config.YoloLevel, configRules []config.PermissionRule, configStore *config.ConfigStore, opts ...Option) Service {
	svc := &permissionService{
		Broker:              pubsub.NewBroker[PermissionRequest](),
		notificationBroker:  pubsub.NewBroker[PermissionNotification](),
		workingDir:          workingDir,
		autoApproveSessions: make(map[string]bool),
		configRules:         configRules,
		sessionRules:        make(map[string][]config.PermissionRule),
		pendingRequests:     csync.NewMap[string, chan permissionResponse](),
		configStore:         configStore,
	}
	svc.allowCache.Store(csync.NewMap[string, struct{}]())
	svc.yoloLevel.Store(int32(yoloLevel))
	svc.bouncerMode.Store(BouncerOff)
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}
