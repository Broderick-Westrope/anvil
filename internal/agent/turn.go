package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/stringext"
)

// turn holds the state of one streamed model run: the session and branch
// leaf it writes to, the assistant message of the current step, and the
// usage capture. Its methods are the fantasy stream callbacks.
type turn struct {
	a            *sessionAgent
	call         SessionAgentCall
	largeModel   Model
	cacheTTL     string
	providerCfg  config.ProviderConfig
	promptPrefix string
	mcpListing   mcpListing
	injected     *injectedMessages
	runID        string
	// parentSessionID is set for subagent sessions.
	parentSessionID string
	// path, set only for a retry or the turn after a failed carry, is the
	// full branch path the turn started from. The first step carries the
	// background results it started but doesn't hold, then clears it.
	path []message.Message

	// genCtx is the request context. persistCtx survives cancellation and
	// is used for persistence that must succeed even when the request is
	// canceled (finish parts, error tool results, leaf sync). Using the
	// plain parent ctx is not enough: for subagents the parent ctx is the
	// root session's generation context, which is canceled by the same
	// escape press. Writes would fail, the child's messages would never be
	// marked canceled, and drilled-in views would keep spinning forever.
	genCtx     context.Context
	persistCtx context.Context

	// mu guards the fields below it, which parallel tool-execution
	// goroutines and the stream callbacks both touch.
	mu           sync.Mutex
	session      session.Session
	leaf         string
	stepMessages []fantasy.Message
	capture      *stepCapture
	prevTurn     turnPrefix
	havePrevTurn bool

	// assistant is the current step's assistant message. PrepareStep sets
	// it and the stream callbacks, which fantasy calls in order, update it.
	assistant *message.Message
	deferred  map[string]restart.DeferredCall

	sanitizedMu sync.Mutex
	sanitized   map[string]bool

	shouldSummarize   bool
	stoppedForRestart bool
	dueToCompact      bool

	// sentAuthToken is the OAuth access token of the attempt in flight.
	sentAuthToken string
	// loginErr is set when refreshing after a 401 found the login revoked,
	// so no retry can succeed until the user logs in again.
	loginErr error

	// uncharged is the usage the provider reported for the current step,
	// until onStepFinish saves it to the session. A step cut off before
	// then, such as by an interrupt during its tools, is charged on the
	// way out instead.
	uncharged *stepCharge
	// persistErr is the persistence failure that stopped the turn. Fantasy
	// ignores OnStepFinish's error, so the turn keeps it and stops itself.
	persistErr error
}

// stepCharge is usage a provider reported for one step.
type stepCharge struct {
	usage fantasy.Usage
	meta  fantasy.ProviderMetadata
}

func (t *turn) persistFailure() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.persistErr
}

// chargeUnfinishedStep saves the usage of a step that ended before
// onStepFinish could, so cost the provider billed is never lost.
func (t *turn) chargeUnfinishedStep() {
	t.mu.Lock()
	charge := t.uncharged
	t.uncharged = nil
	t.mu.Unlock()
	if charge == nil || usageIsZero(charge.usage) {
		return
	}
	sess, err := t.a.sessions.Get(t.persistCtx, t.call.SessionID)
	if err == nil {
		err = t.a.saveSessionUsage(t.persistCtx, t.largeModel, &sess, charge.usage, t.a.openrouterCost(charge.meta), false)
	}
	if err != nil {
		slog.Warn("Failed to charge an unfinished step", "session_id", t.call.SessionID, "error", err)
	}
}

func (t *turn) currentLeaf() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.leaf
}

func (t *turn) setLeaf(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.leaf = id
}

func (t *turn) sessionTitle() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.session.Title
}

// newAgent builds the model agent for this turn, with the listed MCP
// servers' instructions in its system prompt.
func (t *turn) newAgent(agentTools []fantasy.AgentTool, systemPrompt string) fantasy.Agent {
	return fantasy.NewAgent(
		t.largeModel.Model,
		fantasy.WithSystemPrompt(withMCPInstructions(systemPrompt, t.mcpListing)),
		fantasy.WithTools(t.stepTools(agentTools)...),
		fantasy.WithUserAgent(userAgent),
	)
}

func withMCPInstructions(systemPrompt string, listing mcpListing) string {
	if s := mcpInstructions(listing); s != "" {
		systemPrompt += "\n\n<mcp-instructions>\n" + s + "\n</mcp-instructions>"
	}
	return systemPrompt
}

// stepTools returns the tools a step of this turn runs. Every tool reports
// its Go errors to the model here, whoever built it, so no tool error ends
// the turn. Each tool also has the images it returns fitted by imagefit.
func (t *turn) stepTools(agentTools []fantasy.AgentTool) []fantasy.AgentTool {
	guarded := guardSecretPlaceholders(t.deferring(agentTools), t.a.secrets)
	fitted := fitToolImages(wrapToolsWithErrorResults(guarded))
	return withCachedLastTool(t.timed(fitted), t.a.getCacheControlOptions())
}

// withCachedLastTool returns a copy of agentTools whose last tool carries
// opts, which marks the end of the cached prefix for Anthropic. Tool
// instances are shared by every session of an agent, including ones that
// run at once (such as parallel subagents), so the options go on
// a per-turn wrapper rather than on the shared tool.
func withCachedLastTool(agentTools []fantasy.AgentTool, opts fantasy.ProviderOptions) []fantasy.AgentTool {
	if len(agentTools) == 0 {
		return agentTools
	}
	marked := slices.Clone(agentTools)
	last := len(marked) - 1
	marked[last] = &cacheMarkedTool{AgentTool: marked[last], opts: opts}
	return marked
}

// cacheMarkedTool is one turn's view of a shared tool with its own
// provider options.
type cacheMarkedTool struct {
	fantasy.AgentTool
	opts fantasy.ProviderOptions
}

func (c *cacheMarkedTool) ProviderOptions() fantasy.ProviderOptions { return c.opts }

func (c *cacheMarkedTool) SetProviderOptions(opts fantasy.ProviderOptions) { c.opts = opts }

// endStep marks the current step as no longer in flight. prepareStep calls
// it before starting the next step, and the run when it ends.
func (t *turn) endStep() {
	if t.assistant != nil {
		t.a.runningSteps.end(t.assistant.SessionID, t.assistant.ID)
	}
}

// timed returns a copy of agentTools whose tools record on this turn when
// they start running. Like cacheMarkedTool, the wrapper is per turn so the
// shared tool instances carry no per-turn state.
func (t *turn) timed(agentTools []fantasy.AgentTool) []fantasy.AgentTool {
	timed := make([]fantasy.AgentTool, len(agentTools))
	for i, tool := range agentTools {
		timed[i] = &timedTool{AgentTool: tool, turn: t}
	}
	return timed
}

// timedTool is one turn's view of a shared tool that records when each of
// its calls starts running, and restarts that clock when a human answers a
// permission prompt the call raised, so the wait isn't counted. It wraps
// the hooks wrapper, so time spent in hooks counts towards the call.
type timedTool struct {
	fantasy.AgentTool
	turn *turn
}

func (tt *timedTool) Run(ctx context.Context, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	tt.turn.toolStarted(call.ID, time.Now())
	ctx = permission.WithPromptObserver(ctx, call.ID, func(at time.Time) {
		tt.turn.toolStarted(call.ID, at)
	})
	return tt.AgentTool.Run(ctx, call)
}

// toolStarted records that the tool call began running at at. Parallel
// tools call it from their own goroutines, so it holds the turn lock.
func (t *turn) toolStarted(toolCallID string, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.assistant.MarkToolCallStarted(toolCallID, at) {
		return
	}
	// Use persistCtx so a start that races cancellation is still recorded.
	if err := t.a.messages.Update(t.persistCtx, *t.assistant); err != nil {
		slog.Warn("Failed to record tool call start", "tool_call_id", toolCallID, "error", err)
	}
}

// start adds the message this turn begins from to msgs and moves the leaf
// to it: background job notices for a wake, a new user message for a
// prompt, or nothing when retrying a user message that was already
// accepted. It reports false when a wake has no notices to deliver.
func (t *turn) start(ctx context.Context, msgs []message.Message) ([]message.Message, bool, error) {
	a, call, state := t.a, t.call, t.call.state
	if call.wake {
		call.asked.beginWake()
		noticeMsg, woke, err := a.deliverNotices(ctx, call.SessionID, t.leaf, t.wakeClosing())
		if noticeMsg != nil {
			if len(woke) > 0 {
				logWake(call.SessionID, woke)
			}
			a.chargeLeadWakes(call.SessionID, woke)
		}
		if noticeMsg == nil {
			a.refundWake(call.SessionID, call.wakeBudget)
		}
		if err != nil {
			return nil, false, err
		}
		if noticeMsg == nil {
			return nil, false, nil
		}
		t.leaf = noticeMsg.ID
		return append(msgs, *noticeMsg), true, nil
	}
	if state.acceptedUserID != "" {
		return slices.DeleteFunc(msgs, func(m message.Message) bool { return m.ID == state.acceptedUserID }), true, nil
	}
	if m := call.restarted; m != nil && len(m.DeferredCalls) > 0 {
		results, goOn, err := t.runDeferred(ctx, *m)
		if err != nil {
			return nil, false, err
		}
		if !goOn {
			a.restarts.spend(ctx, *m)
			return nil, false, nil
		}
		msgs = append(msgs, results...)
	}
	userMsg, err := a.createUserMessage(ctx, call, t.leaf)
	if err != nil {
		return nil, false, err
	}
	t.leaf = userMsg.ID
	state.acceptedUserID = userMsg.ID
	if userTurn(call) {
		call.asked.beginPrompt(call.Prompt, call.Attachments, userMsg.ID, a.now())
	}
	if m := call.restarted; m != nil {
		a.restarts.spend(ctx, *m)
	}
	return msgs, true, nil
}

// carryMissedResults, at the turn's first step, writes after the leaf a
// carried notice of the background results the turn's path started but
// doesn't hold: ones a carry at navigation missed, or whose notice fell
// off the path when a retry moved the leaf back. It returns nil when there
// were none, or on later steps. It's a backstop, so a failure is logged
// rather than failing the turn.
func (t *turn) carryMissedResults(ctx context.Context) *message.Message {
	if t.path == nil {
		return nil
	}
	path := t.path
	t.path = nil
	_, carried, err := t.a.noticeRouter().carry(ctx, t.call.SessionID, t.currentLeaf(), path, false)
	if err != nil {
		slog.Warn("Failed to carry background results the branch missed", "session_id", t.call.SessionID, "error", err)
		t.call.state.backstopFailed = true
	}
	return carried
}

// authRefresh adapts the call's OnAuthRefresh for fantasy, naming the
// token the failed attempt sent as the rejected one, and keeps a refresh
// that found the login gone so the turn's failure can say so. fantasy
// calls it on the goroutine that ran the attempt, after ModelProvider.
func (t *turn) authRefresh() fantasy.OnAuthRefreshFunc {
	if t.call.OnAuthRefresh == nil {
		return nil
	}
	return func(ctx context.Context, providerErr *fantasy.ProviderError) error {
		err := t.call.OnAuthRefresh(ctx, t.sentAuthToken, providerErr)
		if oauth.LoginRequired(err) {
			t.loginErr = err
		}
		return err
	}
}

// loginRequiredError ends a turn whose 401 couldn't be fixed because the
// provider refused to refresh the login: retrying can't help until the user
// logs in again. It unwraps to the refresh failure rather than the 401, so
// nothing that resumes or refreshes after a 401 tries again.
type loginRequiredError struct {
	cause      error
	refreshErr error
}

func (e *loginRequiredError) Error() string {
	return fmt.Sprintf("%v; refreshing the login failed: %v", e.cause, e.refreshErr)
}

func (e *loginRequiredError) Unwrap() error { return e.refreshErr }

// loginRequiredDetail is what a turn that ended with a loginRequiredError
// tells the user.
const loginRequiredDetail = "The provider revoked this login, so retrying can't help. Log in again (re-authenticate the provider from the model picker; for a Claude login shared with Claude Code, `claude /login` works too), then send your message again."

// recordSentAuthToken notes the OAuth access token of the attempt about to
// be sent, for the turn's own 401 refresh and for the run's after it ends.
func (t *turn) recordSentAuthToken(token string) {
	t.sentAuthToken = token
	t.call.state.sentAuthToken = token
}

// withLoginFailure marks err as needing a new login when the refresh after
// its 401 found the login revoked.
func (t *turn) withLoginFailure(err error) error {
	if err == nil || t.loginErr == nil {
		return err
	}
	return &loginRequiredError{cause: err, refreshErr: t.loginErr}
}

func (t *turn) streamCall(history []fantasy.Message, files []fantasy.FilePart) fantasy.AgentStreamCall {
	call := t.call
	// Don't send MaxOutputTokens if 0. Some providers (e.g. LM Studio)
	// reject it.
	var maxOutputTokens *int64
	if call.MaxOutputTokens > 0 {
		maxOutputTokens = &call.MaxOutputTokens
	}
	headers := sessionHeaders(call.SessionID)
	if t.cacheTTL != "" {
		headers[hourCacheHeader] = t.cacheTTL
	}
	return fantasy.AgentStreamCall{
		Prompt:           message.PromptWithTextAttachments(call.Prompt, call.Attachments),
		Files:            files,
		Messages:         history,
		Headers:          headers,
		ProviderOptions:  call.ProviderOptions,
		MaxOutputTokens:  maxOutputTokens,
		TopP:             call.TopP,
		Temperature:      call.Temperature,
		PresencePenalty:  call.PresencePenalty,
		TopK:             call.TopK,
		FrequencyPenalty: call.FrequencyPenalty,
		PrepareStep:      t.prepareStep,
		// Set on the call: fantasy's Stream doesn't apply an agent-level
		// repair function.
		RepairToolCall: repairToolCall(t.mcpListing),
		OnReasoningStart: func(_ string, reasoning fantasy.ReasoningContent) error {
			t.assistant.AppendReasoningContent(reasoning.Text)
			return t.a.messages.Update(t.genCtx, *t.assistant)
		},
		OnReasoningDelta: func(_ string, text string) error {
			t.assistant.AppendReasoningContent(text)
			return t.a.messages.Update(t.genCtx, *t.assistant)
		},
		OnReasoningEnd:   t.onReasoningEnd,
		OnTextDelta:      t.onTextDelta,
		OnToolInputStart: t.onToolInputStart,
		OnRetry:          t.onRetry,
		OnAuthRefresh:    t.authRefresh(),
		OnStreamFinish:   t.onStreamFinish,
		// ModelProvider is re-read on each attempt so a stream retried
		// after OnAuthRefresh picks up the model rebuilt against the
		// refreshed credentials rather than the stale one.
		ModelProvider: func() fantasy.LanguageModel {
			model := t.a.largeModel.Get()
			t.recordSentAuthToken(model.authToken)
			return model.Model
		},
		OnToolCall:   t.onToolCall,
		OnToolResult: t.onToolResult,
		OnStepFinish: t.onStepFinish,
		StopWhen: []fantasy.StopCondition{
			t.stopForRestart,
			func([]fantasy.StepResult) bool { return t.persistFailure() != nil },
			t.contextNearlyFull,
			func(steps []fantasy.StepResult) bool {
				return hasRepeatedToolCalls(steps, loopDetectionWindowSize, loopDetectionMaxRepeats)
			},
		},
	}
}

func (t *turn) prepareStep(callContext context.Context, options fantasy.PrepareStepFunctionOptions) (_ context.Context, prepared fantasy.PrepareStepResult, err error) {
	a := t.a
	prepared.Messages = t.injected.apply(options.Messages)
	for i := range prepared.Messages {
		prepared.Messages[i].ProviderOptions = nil
	}

	// Use latest tools (updated by SetTools when MCP tools change).
	prepared.Tools = t.stepTools(a.tools.Copy())

	if a.jobEvents != nil {
		// Each notice goes under the one before, so what's stored is what's
		// sent.
		inject := func(msg *message.Message) {
			t.setLeaf(msg.ID)
			aiMessages := msg.ToAIMessage()
			t.injected.add(options.Messages, aiMessages...)
			prepared.Messages = append(prepared.Messages, aiMessages...)
		}
		if carried := t.carryMissedResults(callContext); carried != nil {
			sources, _ := carried.NoticeSources()
			t.call.asked.carried(sources)
			inject(carried)
		}
		noticeMsg, _, deliverErr := a.deliverNotices(callContext, t.call.SessionID, t.currentLeaf(), t.wakeClosing())
		if deliverErr != nil {
			return callContext, prepared, deliverErr
		}
		if noticeMsg != nil {
			inject(noticeMsg)
		}
	}
	if err := t.deliverSteers(callContext, options.Messages, &prepared); err != nil {
		return callContext, prepared, err
	}

	prepared.Messages = a.workaroundProviderMediaLimitations(prepared.Messages, t.largeModel)
	addCacheControl(prepared.Messages, a.getCacheControlOptions())
	prepared.Messages = frameMessages(t.promptPrefix, t.providerCfg, prepared.Messages)

	t.mu.Lock()
	t.stepMessages = cloneFantasyMessages(prepared.Messages)
	t.mu.Unlock()

	assistantMsg, err := a.messages.Create(callContext, t.call.SessionID, message.CreateMessageParams{
		Role:            message.Assistant,
		Parts:           []message.ContentPart{},
		Model:           t.largeModel.ModelCfg.Model,
		Provider:        t.largeModel.ModelCfg.Provider,
		ParentMessageID: t.currentLeaf(),
	})
	if err != nil {
		return callContext, prepared, localPersistence(callContext, err)
	}
	t.call.state.assistantIDs = append(t.call.state.assistantIDs, assistantMsg.ID)
	t.setLeaf(assistantMsg.ID)
	t.endStep()
	a.runningSteps.start(assistantMsg.SessionID, assistantMsg.ID)
	// The capture starts after the message is created so
	// request_started_at is as close to the provider request as
	// PrepareStep allows.
	if a.usageRecorder != nil {
		stepUsage := a.newCapture(usageKindTurn, t.runID, t.call.SessionID, t.parentSessionID, t.largeModel, prepared.Tools, prepared.Messages)
		stepUsage.stepIndex = options.StepNumber
		stepUsage.cacheTTL = t.cacheTTL
		stepUsage.messageID = assistantMsg.ID
		t.mu.Lock()
		if t.havePrevTurn {
			stepUsage.comparePrefix(t.prevTurn)
		}
		t.capture = stepUsage
		t.mu.Unlock()
	}
	callContext = context.WithValue(callContext, tools.MessageIDContextKey, assistantMsg.ID)
	callContext = context.WithValue(callContext, tools.SupportsImagesContextKey, t.largeModel.CatwalkCfg.SupportsImages)
	callContext = context.WithValue(callContext, tools.ModelNameContextKey, t.largeModel.CatwalkCfg.Name)
	callContext = context.WithValue(callContext, ownerKey{}, struct{}{})
	t.assistant = &assistantMsg
	return callContext, prepared, nil
}

// deliverSteers persists the human steers pending for a subagent run as
// one subagent_injection message and adds it to the step. Steers that
// can't be persisted stay pending, so the call hands them back.
func (t *turn) deliverSteers(ctx context.Context, stepMessages []fantasy.Message, prepared *fantasy.PrepareStepResult) error {
	if t.call.steering == nil {
		return nil
	}
	steers := t.call.steering.takePending()
	if len(steers) == 0 {
		return nil
	}
	msg, err := t.a.createInjectionMessage(ctx, t.call.SessionID, t.currentLeaf(), steers)
	if err != nil {
		t.call.steering.restore(steers)
		return localPersistence(ctx, fmt.Errorf("deliver steer: %w", err))
	}
	t.call.steering.recordDelivered(steers...)
	t.setLeaf(msg.ID)
	aiMessages := msg.ToAIMessage()
	t.injected.add(stepMessages, aiMessages...)
	prepared.Messages = append(prepared.Messages, aiMessages...)
	return nil
}

// addCacheControl marks the last system message and the last two messages
// for prompt caching with opts.
func addCacheControl(msgs []fantasy.Message, opts fantasy.ProviderOptions) {
	lastSystemRoleInx := 0
	systemMessageUpdated := false
	for i, msg := range msgs {
		if msg.Role == fantasy.MessageRoleSystem {
			lastSystemRoleInx = i
		} else if !systemMessageUpdated {
			msgs[lastSystemRoleInx].ProviderOptions = opts
			systemMessageUpdated = true
		}
		if i > len(msgs)-3 {
			msgs[i].ProviderOptions = opts
		}
	}
}

func (t *turn) onReasoningEnd(_ string, reasoning fantasy.ReasoningContent) error {
	if anthropicData, ok := reasoning.ProviderMetadata[anthropic.Name]; ok {
		if meta, ok := anthropicData.(*anthropic.ReasoningOptionMetadata); ok {
			t.assistant.AppendReasoningSignature(meta.Signature)
		}
	}
	if googleData, ok := reasoning.ProviderMetadata[google.Name]; ok {
		if meta, ok := googleData.(*google.ReasoningMetadata); ok {
			t.assistant.AppendThoughtSignature(meta.Signature, meta.ToolID)
		}
	}
	if openaiData, ok := reasoning.ProviderMetadata[openai.Name]; ok {
		if meta, ok := openaiData.(*openai.ResponsesReasoningMetadata); ok {
			t.assistant.SetReasoningResponsesData(meta)
		}
	}
	t.assistant.FinishThinking()
	return t.a.messages.Update(t.genCtx, *t.assistant)
}

func (t *turn) onTextDelta(_ string, text string) error {
	// Strip leading newline from initial text content. This is
	// particularly important in non-interactive mode where leading
	// newlines are very visible.
	if len(t.assistant.Parts) == 0 {
		text = strings.TrimPrefix(text, "\n")
	}
	t.assistant.AppendContent(text)
	return t.a.messages.Update(t.genCtx, *t.assistant)
}

func (t *turn) onToolInputStart(id string, toolName string) error {
	t.assistant.AddToolCall(message.ToolCall{
		ID:               id,
		Name:             toolName,
		ProviderExecuted: false,
		Finished:         false,
	})
	// Use persistCtx so the update succeeds even if the request is
	// canceled mid-stream.
	return t.a.messages.Update(t.persistCtx, *t.assistant)
}

func (t *turn) onRetry(err *fantasy.ProviderError, delay time.Duration) {
	slog.Warn("Provider request failed, retrying", providerRetryLogFields(err, delay)...)
	t.mu.Lock()
	if t.capture != nil {
		t.capture.retries++
	}
	t.mu.Unlock()
	// Reset streamed content so the retried response doesn't concatenate
	// with partial content from the failed attempt. On the final attempt
	// (no more retries), any partial content stays in the message as
	// useful context beneath the error.
	t.assistant.ResetStreamedContent()
	if updateErr := t.a.messages.Update(t.genCtx, *t.assistant); updateErr != nil {
		slog.Error("Failed to reset message on retry", "error", updateErr)
	}
}

// onStreamFinish fires as soon as the provider reports usage, before tools
// run, so steps whose tools later fail are still recorded. fantasy
// (v0.48.4) calls it from its agent processStepStream on the finish part,
// inside the per-step retry closure in its agent Stream. A retried attempt
// that failed before its finish part never reaches it, so a retried request
// is recorded once, by the attempt that finished. A tool's Go error becomes
// an error result for the model (errorResultTool, and fantasy's
// executeSingleTool), not a step error; under a canceled context fantasy
// returns ctx.Err(), which isn't retried. So a finished step is not retried
// and is recorded once. The triage skill still checks for duplicates
// defensively.
func (t *turn) onStreamFinish(usage fantasy.Usage, reason fantasy.FinishReason, meta fantasy.ProviderMetadata) error {
	if t.a.chiefSummary {
		t.a.lastCacheWrite.Set(t.call.SessionID, t.a.cacheWriteNow(t.largeModel))
	}
	finished := time.Now()
	t.mu.Lock()
	t.uncharged = &stepCharge{usage: usage, meta: meta}
	if t.capture == nil {
		t.mu.Unlock()
		return nil
	}
	// Snapshot the capture so the row is built outside the lock.
	snapshot := *t.capture
	t.prevTurn, t.havePrevTurn = snapshot.turnPrefix(), true
	t.a.lastTurn.Set(t.call.SessionID, t.prevTurn)
	t.mu.Unlock()
	t.a.usageRecorder.Record(t.a.newRow(&snapshot, usage, reason, meta, finished))
	return nil
}

func (t *turn) onToolCall(tc fantasy.ToolCallContent) error {
	input, wasSanitized := sanitizeToolInput(tc.ToolName, tc.ToolCallID, tc.Input)
	if wasSanitized {
		t.sanitizedMu.Lock()
		t.sanitized[tc.ToolCallID] = true
		t.sanitizedMu.Unlock()
	}
	t.assistant.AddToolCall(message.ToolCall{
		ID:               tc.ToolCallID,
		Name:             tc.ToolName,
		Input:            input,
		ProviderExecuted: false,
		Finished:         true,
	})
	// Use persistCtx so the update succeeds even if the request is
	// canceled mid-stream.
	return t.a.messages.Update(t.persistCtx, *t.assistant)
}

// interruptedToolResult answers tool calls that interrupt+steer cut off.
const interruptedToolResult = "Interrupted by user"

// cutOffByInterrupt reports whether result is a tool that failed only
// because interrupt+steer cancelled it. Errors a tool returned on its own,
// including a nested task call's result, are kept as they are.
func cutOffByInterrupt(ctx context.Context, result fantasy.ToolResultContent) bool {
	if !errors.Is(context.Cause(ctx), errSubagentInterrupted) {
		return false
	}
	out, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](result.Result)
	return ok && errors.Is(out.Error, context.Canceled)
}

func (t *turn) onToolResult(result fantasy.ToolResultContent) error {
	if t.isDeferred(result.ToolCallID) {
		return nil
	}
	toolResult := t.a.convertToToolResult(result)
	toolResult.FinishedAt = time.Now().UnixMilli()
	t.sanitizedMu.Lock()
	wasSanitized := t.sanitized[result.ToolCallID]
	t.sanitizedMu.Unlock()
	if wasSanitized {
		toolResult.Content = "Tool call failed: arguments were not valid JSON. Please check your tool call format and try again."
		toolResult.IsError = true
	}
	if cutOffByInterrupt(t.genCtx, result) {
		toolResult.Content = interruptedToolResult
	}
	// Hold the lock across the entire read→create→update sequence.
	// OnToolResult may be called from parallel tool-execution goroutines;
	// without the lock two goroutines could read the same leaf and create
	// sibling messages (an unintended fork).
	t.mu.Lock()
	defer t.mu.Unlock()
	// Use persistCtx: a completed tool result must be recorded even when
	// cancellation races the tool goroutine, or the error path would
	// misrecord the success as a canceled call.
	toolMsg, err := t.a.messages.Create(t.persistCtx, t.assistant.SessionID, message.CreateMessageParams{
		Role:            message.Tool,
		Parts:           []message.ContentPart{toolResult},
		ParentMessageID: t.leaf,
	})
	if err != nil {
		return err
	}
	t.leaf = toolMsg.ID
	t.a.trackJob(t.persistCtx, t.assistant.SessionID, t.assistant.ID, toolResult, toolMsg.ID)
	return nil
}

var stepFinishReasons = map[fantasy.FinishReason]message.FinishReason{
	fantasy.FinishReasonLength:    message.FinishReasonMaxTokens,
	fantasy.FinishReasonStop:      message.FinishReasonEndTurn,
	fantasy.FinishReasonToolCalls: message.FinishReasonToolUse,
	// The provider's safety classifier stopped the model (Anthropic
	// stop_reason=refusal, OpenAI content_filter). The TUI owns the display
	// copy; only the reason is persisted so the UI can show a REFUSED
	// banner.
	fantasy.FinishReasonContentFilter: message.FinishReasonContentFilter,
}

func (t *turn) onStepFinish(stepResult fantasy.StepResult) error {
	for _, w := range stepResult.Warnings {
		slog.Warn("Provider warning", "type", w.Type, "message", w.Message)
	}
	finishReason := cmp.Or(stepFinishReasons[stepResult.FinishReason], message.FinishReasonUnknown)
	if finishReason == message.FinishReasonContentFilter {
		slog.Warn("Provider content filter stopped the model",
			"session_id", t.call.SessionID,
			"finish_reason", string(stepResult.FinishReason),
		)
	}
	// If a tool result halted the turn (e.g. a hook halt or a permission
	// denial), the step ends on FinishReasonToolCalls but the model will
	// not be called again. Treat it as the end of the turn so the UI can
	// render the assistant footer.
	if finishReason == message.FinishReasonToolUse && stopsTurn(stepResult) {
		finishReason = message.FinishReasonEndTurn
	}
	t.assistant.AddFinish(finishReason, "", "")
	t.mu.Lock()
	defer t.mu.Unlock()

	updatedSession, err := t.a.sessions.Get(t.genCtx, t.call.SessionID)
	if err != nil {
		return t.failPersist(err)
	}
	usage, estimated := fallbackStepUsage(t.stepMessages, stepResult)
	if err := t.a.saveSessionUsage(t.genCtx, t.largeModel, &updatedSession, usage, t.a.openrouterCost(stepResult.ProviderMetadata), estimated); err != nil {
		return t.failPersist(err)
	}
	t.uncharged = nil
	t.session = updatedSession
	if err := t.a.messages.Update(t.genCtx, *t.assistant); err != nil {
		return t.failPersist(err)
	}
	return nil
}

// failPersist records err from onStepFinish so the turn stops and reports
// it. The caller must hold t.mu.
func (t *turn) failPersist(err error) error {
	err = localPersistence(t.genCtx, err)
	if t.persistErr == nil {
		t.persistErr = err
	}
	return err
}

func stopsTurn(stepResult fantasy.StepResult) bool {
	for _, tr := range stepResult.Content.ToolResults() {
		if tr.StopTurn {
			return true
		}
	}
	return false
}

func (t *turn) stopForRestart(steps []fantasy.StepResult) bool {
	if !t.hasDeferred() && (!t.a.admission.draining.Load() || len(steps) == 0) {
		return false
	}
	if !t.hasDeferred() {
		last := steps[len(steps)-1]
		if len(last.Content.ToolCalls()) == 0 || stopsTurn(last) {
			return false
		}
	}
	t.stoppedForRestart = true
	t.dueToCompact = t.nearlyFull()
	return true
}

// contextNearlyFull stops the stream and marks the turn for summarizing
// when the session's prompt is close to the model's context window.
func (t *turn) contextNearlyFull(_ []fantasy.StepResult) bool {
	if !t.nearlyFull() {
		return false
	}
	t.shouldSummarize = true
	return true
}

func (t *turn) nearlyFull() bool {
	cw := int64(t.largeModel.CatwalkCfg.ContextWindow)
	// If context window is unknown (0), skip auto-summarize to avoid
	// immediately truncating custom/local models.
	if cw == 0 || t.a.disableAutoSummarize {
		return false
	}
	threshold := int64(float64(cw) * smallContextWindowRatio)
	if cw >= largeContextWindowThreshold {
		threshold = largeContextWindowBuffer
	}
	return cw-t.session.PromptTokens <= threshold
}

// recordFailure closes the failed step: it finishes open tool calls, gives
// every tool call without a result an error result, sets the assistant
// message's finish reason from err, and syncs the session leaf.
func (t *turn) recordFailure(err error) error {
	if t.assistant == nil {
		return nil
	}
	isCancelErr := errors.Is(err, context.Canceled)
	// Ensure we finish thinking on error to close the reasoning state.
	t.assistant.FinishThinking()
	// Use persistCtx: genCtx has been canceled, and for subagents the
	// parent ctx is canceled too.
	msgs, listErr := t.a.messages.List(t.persistCtx, t.assistant.SessionID)
	if listErr != nil {
		return listErr
	}
	answered := make(map[string]bool)
	for _, msg := range msgs {
		if msg.Role != message.Tool {
			continue
		}
		for _, tr := range msg.ToolResults() {
			answered[tr.ToolCallID] = true
		}
	}
	content := "There was an error while executing the tool"
	if isCancelErr {
		content = "Error: user cancelled assistant tool calling"
	}
	cause := context.Cause(t.genCtx)
	if errors.Is(cause, errSubagentInterrupted) {
		content = interruptedToolResult
	}
	if errors.Is(cause, errRestartCancelled) {
		content = restartInterruptedToolResult
	}
	for _, tc := range t.assistant.ToolCalls() {
		if !tc.Finished {
			tc.Finished = true
			tc.Input = "{}"
			t.assistant.AddToolCall(tc)
			if updateErr := t.a.messages.Update(t.persistCtx, *t.assistant); updateErr != nil {
				return updateErr
			}
		}
		if answered[tc.ID] || t.isDeferred(tc.ID) {
			continue
		}
		errToolMsg, createErr := t.a.messages.Create(t.persistCtx, t.assistant.SessionID, message.CreateMessageParams{
			Role: message.Tool,
			Parts: []message.ContentPart{message.ToolResult{
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    content,
				IsError:    true,
				FinishedAt: time.Now().UnixMilli(),
			}},
			ParentMessageID: t.currentLeaf(),
		})
		if createErr != nil {
			return createErr
		}
		t.setLeaf(errToolMsg.ID)
	}
	reason, title, detail := failureFinish(err)
	if errors.Is(cause, errRestartCancelled) {
		title = restartCancelledTitle
	}
	t.assistant.AddFinish(reason, title, detail)
	if updateErr := t.a.messages.Update(t.persistCtx, *t.assistant); updateErr != nil {
		return updateErr
	}
	// Ensure the session's leaf pointer is synced and published so the UI
	// reflects the current position (e.g. branch dialog). message.Create
	// already advanced the DB leaf, but no session pubsub event was fired
	// because OnStepFinish never ran.
	if moveErr := t.a.sessions.MoveLeaf(t.persistCtx, t.call.SessionID, t.currentLeaf()); moveErr != nil {
		slog.Warn("Failed to sync session leaf after error", "err", moveErr)
	}
	return nil
}

const contextTooLargeHint = "The conversation is too long for this model. Switch to a model with a larger context window or rewind to an earlier message; Summarize Session may also help, since a summary sends less (all three are in the TUI)."

// failureFinish returns the finish reason, title and detail to show for a
// stream that ended with err.
func failureFinish(err error) (reason message.FinishReason, title, detail string) {
	const defaultTitle = "Provider Error"
	var fantasyErr *fantasy.Error
	var providerErr *fantasy.ProviderError
	var timeoutErr *requestTimeoutError
	if errors.Is(err, context.Canceled) {
		return message.FinishReasonCanceled, "User canceled request", ""
	}
	if _, ok := errors.AsType[*loginRequiredError](err); ok {
		return message.FinishReasonError, "Login revoked", loginRequiredDetail
	}
	// Before the provider branches, so our own deadline is never reported
	// as a provider error.
	if errors.As(err, &timeoutErr) {
		return message.FinishReasonError, "Request timed out", timeoutErr.userMessage()
	}
	if errors.As(err, &providerErr) {
		detail = providerErr.Message
		if providerErr.IsContextTooLarge() {
			detail += "\n\n" + contextTooLargeHint
		}
		return message.FinishReasonError, cmp.Or(stringext.Capitalize(providerErr.Title), defaultTitle), detail
	}
	if errors.As(err, &fantasyErr) {
		return message.FinishReasonError, cmp.Or(stringext.Capitalize(fantasyErr.Title), defaultTitle), fantasyErr.Message
	}
	if fantasy.IsTransportError(err) {
		wrapped := fantasy.NewTransportError(err)
		return message.FinishReasonError, stringext.Capitalize(wrapped.Title), wrapped.Message
	}
	return message.FinishReasonError, defaultTitle, err.Error()
}
