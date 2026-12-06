package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

// maxReturnedSteers bounds the returned steers waiting for their session
// to be shown; the oldest are dropped beyond it.
const maxReturnedSteers = 50

const (
	// noTextOutput is the result of a subagent that finished without text.
	noTextOutput = "Sub-agent completed but produced no text output."
	// subagentInterruptedText continues a subagent whose interrupting
	// steer was already delivered before its attempt was cancelled.
	subagentInterruptedText = "You were interrupted. Continue, taking the latest message into account."
	// subagentCostTimeout bounds the cost rollup after each attempt, which
	// runs even when the call was cancelled.
	subagentCostTimeout = 5 * time.Second
)

// SubagentSteersReturned reports human steers that a task call ended
// without delivering, so the UI can give the text back.
type SubagentSteersReturned struct {
	// RootSessionID is the top-level session the subagent works for,
	// whose editor gets the steers back.
	RootSessionID string
	// SessionID is the subagent's child session.
	SessionID string
	Steers    []string
	// Reason says why the steers weren't delivered.
	Reason string
}

// subAgentParams holds the parameters for running a subagent.
type subAgentParams struct {
	Agent SessionAgent
	// AgentType and Depth are stored as the new subagent's identity. A
	// task subagent has an AgentType; other callers, such as
	// agentic_fetch, leave it empty and get no identity, handle or
	// automatic resume.
	AgentType      string
	Depth          int
	SessionID      string
	AgentMessageID string
	ToolCallID     string
	Prompt         string
	SessionTitle   string
	// Resume, when set, continues this existing subagent with Prompt
	// instead of starting a new one.
	Resume *session.Subagent
	// OnSession, when set, is called with the child session's ID before
	// the agent runs, for custom session configuration.
	OnSession func(sessionID string)
	// Background asks for the call to report through a notice instead of
	// its tool result, when the session can receive one.
	Background bool
}

// childSession describes the session a subagent runs in.
type childSession struct {
	ID, ParentID, Title string
	// Existing marks a child session that already exists, such as a
	// resumed subagent's.
	Existing bool
	// CallID, when set, is the task call charged the child's new cost.
	CallID string
	// OnCreate, when set, is called once the session exists.
	OnCreate func(sessionID string)
}

// inChildSession runs fn in a child session of s.ParentID, creating it
// unless it exists, then rolls the child's new cost up to the parent and
// hands its surviving background jobs to the parent. It returns the
// hand-off inventory, empty when there were no jobs. Every subagent run,
// from the task tool or a branch summary, goes through here.
func (c *coordinator) inChildSession(ctx context.Context, s childSession, fn func(ctx context.Context, sessionID string) error) (handedOff string, err error) {
	// Detach from any submission owner ctx carries: the child's turns are
	// admitted as their own submissions, not run in place as, or rejected
	// as, the parent's owner.
	ctx = context.WithValue(ctx, ownerKey{}, struct{}{})
	sessionID := s.ID
	if !s.Existing {
		var created session.Session
		created, err = c.sessions.CreateTaskSession(ctx, s.ID, s.ParentID, s.Title)
		if err != nil {
			return "", fmt.Errorf("create session: %w", err)
		}
		sessionID = created.ID
	}
	defer func() {
		handedOff = handOffSubagentJobs(shell.GetBackgroundShellManager(), c.jobEvents, sessionID, s.ParentID)
	}()
	c.permissions.InheritAutoApproveSession(s.ParentID, sessionID)
	defer c.permissions.RevokeAutoApproveSession(sessionID)
	defer c.rollUpChildCost(ctx, sessionID, s.CallID)
	if s.OnCreate != nil {
		s.OnCreate(sessionID)
	}
	return "", fn(ctx, sessionID)
}

// rollUpChildCost adds the child's cost since the last rollup to its
// parent. It's best effort, and runs even after cancellation: a failure
// here must not discard output the subagent already produced.
func (c *coordinator) rollUpChildCost(ctx context.Context, childID, callID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), subagentCostTimeout)
	defer cancel()
	if err := c.sessions.RollUpChildCost(ctx, childID, callID); err != nil {
		slog.Warn("Failed to roll up subagent cost", "child_session", childID, "error", err)
	}
}

// errSubAgentRun marks a failure the task tool reports back to the model
// as a tool error rather than failing the tool call. cause, when set, is
// what cancelled the call.
type errSubAgentRun struct {
	msg   string
	cause error
}

func (e errSubAgentRun) Error() string { return e.msg }

func (e errSubAgentRun) Unwrap() error { return e.cause }

// taskCall is one task tool call: a new subagent or a resume, holding the
// lease on its child session from start to final result.
type taskCall struct {
	// id is the call's agent tool session ID (messageID$$toolCallID).
	id     string
	lease  *subagentLease
	params subAgentParams
	handle string
	output string
	// recoveries names each transient failure the call resumed after.
	recoveries []string
	// resumes counts the resumes that used the budget: those that didn't
	// wait for the network.
	resumes int
	// costCall is the call charged the child's cost: id for task calls,
	// "" for callers without call links.
	costCall string
	// background marks a call that reports through a notice.
	background bool
	// unreadFollowUps are follow-ups the call ended without delivering.
	unreadFollowUps []string
	// replies are the attempts' replies, in order. An attempt that ends
	// with steers or follow-ups still to deliver keeps its reply, so the
	// next one doesn't replace it in the result.
	replies []string
}

// runSubAgent runs a task call in its child session and returns the
// subagent's output as the tool's response. Transient failures resume the
// same child automatically; every response ends with the subagent's
// handle so the caller can resume it.
func (c *coordinator) runSubAgent(ctx context.Context, params subAgentParams) (fantasy.ToolResponse, error) {
	ignoredBackground := false
	if params.Background {
		if c.backgroundAvailable(ctx, params.SessionID) {
			return c.runSubAgentInBackground(ctx, params)
		}
		ignoredBackground = true
	}
	tc, child, kind := c.newTaskCall(params)

	callCtx, cancelCall := context.WithCancelCause(ctx)
	defer cancelCall(nil)
	lease, refusal := c.acquireOrFollowUp(ctx, tc, child.ID, cancelCall)
	if lease == nil {
		return refusal, nil
	}
	defer c.leases.release(lease)
	tc.lease = lease

	handedOff, err := c.inChildSession(callCtx, child, func(ctx context.Context, sessionID string) error {
		if err := c.recordTaskCall(ctx, tc, sessionID, kind); err != nil {
			return err
		}
		return c.runTaskAttempts(ctx, tc, sessionID)
	})
	c.finaliseLease(ctx, tc, err)
	if child.CallID != "" {
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), subagentCostTimeout)
		finishErr := c.sessions.FinishSubagentCall(finishCtx, tc.id)
		if finishErr != nil {
			slog.Warn("Failed to record the end of a task call", "call", tc.id, "error", finishErr)
		}
		cancel()
	}
	resp, err := tc.response(err, handedOff)
	if err == nil && ignoredBackground {
		resp.Content = foregroundNote + "\n\n" + resp.Content
	}
	return resp, err
}

// newTaskCall describes the call params asks for and the child session it
// runs in.
func (c *coordinator) newTaskCall(params subAgentParams) (*taskCall, childSession, session.SubagentCallKind) {
	callID := c.sessions.CreateAgentToolSessionID(params.AgentMessageID, params.ToolCallID)
	child := childSession{ID: callID, ParentID: params.SessionID, Title: params.SessionTitle, OnCreate: params.OnSession}
	kind := session.SubagentCallNew
	tc := &taskCall{id: callID, params: params}
	if params.Resume != nil {
		child.ID, child.Existing, kind = params.Resume.SessionID, true, session.SubagentCallResume
		tc.handle = params.Resume.Handle
	}
	if params.AgentType != "" {
		child.CallID, tc.costCall = callID, callID
	}
	return tc, child, kind
}

// followUpFinalisingWait bounds how long a resume waits for a call that's
// building its result to release the child.
const followUpFinalisingWait = 10 * time.Second

// acquireOrFollowUp leases the child to tc. When another call is running
// there and tc resumes it, tc's prompt goes to that call as a follow-up
// instead, and it returns no lease and the tool response. A call already
// building its result is waited for, so the resume runs once it ends.
func (c *coordinator) acquireOrFollowUp(ctx context.Context, tc *taskCall, childID string, cancelCall context.CancelCauseFunc) (*subagentLease, fantasy.ToolResponse) {
	for {
		lease, err := c.leases.acquire(childID, tc.params.SessionID, tc.id, cancelCall)
		if err == nil {
			if tc.params.Resume != nil {
				if refusal := c.runningElsewhere(ctx, childID, tc.handle); refusal != "" {
					c.leases.release(lease)
					return nil, fantasy.NewTextErrorResponse(refusal + "\n\nsubagent_id: " + tc.handle)
				}
			}
			return lease, fantasy.ToolResponse{}
		}
		if tc.params.Resume == nil {
			// A new call's child session is its own, so only a repeated
			// tool call ID gets here.
			return nil, fantasy.NewTextErrorResponse("This task call is already running.")
		}
		// A lease released since the acquire leaves nothing to wait for, so
		// the next acquire takes the child.
		running := c.leases.get(childID)
		if running != nil {
			if running.followUp(tc.params.Prompt) == nil {
				return nil, fantasy.NewTextResponse(fmt.Sprintf(
					"Subagent %s is still running, so your message was queued for it. It reads the message at its next step, and its result will show what it did with it.\n\nsubagent_id: %s",
					tc.handle, tc.handle))
			}
			select {
			case <-running.done:
			case <-ctx.Done():
				return nil, fantasy.NewTextErrorResponse("Cancelled while waiting for subagent " + tc.handle + " to finish.")
			case <-time.After(followUpFinalisingWait):
				return nil, fantasy.NewTextErrorResponse(fmt.Sprintf(
					"Subagent %s is finishing; resume it after its result arrives.\n\nsubagent_id: %s", tc.handle, tc.handle))
			}
		}
	}
}

// runningElsewhere says why handle's child can't be resumed when a live
// Anvil process other than this one may be running a background call in
// it, which this process's leases can't see; "" when none is.
func (c *coordinator) runningElsewhere(ctx context.Context, childID, handle string) string {
	calls, err := c.sessions.ListPendingBackgroundCalls(ctx)
	if err != nil {
		return fmt.Sprintf("Couldn't check whether another Anvil process is running subagent %s: %s. Try again.", handle, err)
	}
	for _, call := range calls {
		if call.SessionID == childID && call.State == session.SubagentCallRunning &&
			call.InstanceID != c.instanceID && !jobstore.InstanceDead(call.InstanceID, call.Pid, call.InstanceStartToken, jobstore.HeartbeatUnknown, c.instanceID) {
			return fmt.Sprintf("Subagent %s is running in the background in another Anvil process; resume it there, or after its result arrives.", handle)
		}
	}
	return ""
}

// finaliseLease stops the call taking messages. Human steers it never
// delivered go back to the human; follow-ups are listed in its result.
func (c *coordinator) finaliseLease(ctx context.Context, tc *taskCall, callErr error) {
	var steers []message.InjectionContent
	for _, inj := range tc.lease.finalise() {
		if inj.Kind == message.InjectionKindFollowUp {
			tc.unreadFollowUps = append(tc.unreadFollowUps, inj.Text)
		} else {
			steers = append(steers, inj)
		}
	}
	if len(steers) > 0 {
		root := cmp.Or(tools.GetRootSessionFromContext(ctx), tc.params.SessionID)
		c.handBackSteers(root, tc.lease.childID, steers, callErr)
	}
}

// response is the tool response of a call that ended with err, having
// handed handedOff to its parent. Every response ends with the subagent's
// handle, when it has one, so the caller can resume it.
func (tc *taskCall) response(err error, handedOff string) (fantasy.ToolResponse, error) {
	var runErr errSubAgentRun
	if err != nil && !errors.As(err, &runErr) && tc.handle != "" {
		// The subagent exists, so the orchestrator gets its handle to
		// resume it, rather than a failed tool call.
		err = errSubAgentRun{msg: fmt.Sprintf("Failed to run subagent: %s", err)}
	}
	var resp fantasy.ToolResponse
	if errors.As(err, &runErr) {
		resp = fantasy.NewTextErrorResponse(runErr.msg)
	} else if err != nil {
		if handedOff != "" {
			slog.Warn("Subagent jobs handed off after error", "parent_session", tc.params.SessionID, "inventory", handedOff)
		}
		return fantasy.ToolResponse{}, err
	} else if tc.output == "" {
		resp = fantasy.NewTextErrorResponse(noTextOutput)
	} else {
		resp = fantasy.NewTextResponse(tc.output)
		if recovered := tc.recoveryLine(); recovered != "" {
			resp.Content += "\n\n" + recovered
		}
	}
	if handedOff != "" {
		resp.Content += "\n\n" + handedOff
	}
	if summary := injectionSummary(tc.lease.deliveredInjections()); summary != "" {
		resp.Content += "\n\n" + summary
	}
	if len(tc.unreadFollowUps) > 0 {
		resp.Content += "\n\nFollow-ups the subagent never read:\n- " + strings.Join(tc.unreadFollowUps, "\n- ")
	}
	if tc.handle != "" {
		resp.Content += "\n\nsubagent_id: " + tc.handle
	}
	return resp, nil
}

// recordTaskCall stores a new subagent's identity, and every call's link
// to its child session, before the child's first step.
func (c *coordinator) recordTaskCall(ctx context.Context, tc *taskCall, sessionID string, kind session.SubagentCallKind) error {
	if tc.params.AgentType == "" {
		return nil
	}
	if tc.params.Resume == nil {
		model := tc.params.Agent.Model().ModelCfg
		sub, err := c.sessions.CreateSubagent(ctx, session.Subagent{
			SessionID:       sessionID,
			ParentSessionID: tc.params.SessionID,
			Origin:          session.SubagentOriginTask,
			AgentType:       tc.params.AgentType,
			Depth:           tc.params.Depth,
			Provider:        model.Provider,
			Model:           model.Model,
		})
		if err != nil {
			return fmt.Errorf("store subagent identity: %w", err)
		}
		tc.handle = sub.Handle
	}
	link := session.SubagentCall{ID: tc.id, SessionID: sessionID, Kind: kind}
	if tc.background {
		link.Background, link.State, link.InstanceID, link.Pid = true, session.SubagentCallRunning, c.instanceID, os.Getpid()
		link.InstanceStartToken = jobstore.SelfStartToken
	}
	err := c.sessions.CreateSubagentCall(ctx, link)
	if err != nil {
		return fmt.Errorf("link task call to subagent: %w", err)
	}
	return nil
}

// runTaskAttempts runs the subagent until it finishes with no steers left
// to deliver, resuming it after interrupts and transient failures. Each
// attempt continues the same child session with a new message: the
// orchestrator's prompt, a human steer, or the harness's continue.
func (c *coordinator) runTaskAttempts(ctx context.Context, tc *taskCall, sessionID string) error {
	next := SessionAgentCall{Prompt: message.EscapeInjectionTags(tc.params.Prompt)}
	if tc.params.Resume != nil {
		next = tc.injection(message.InjectionContent{
			Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, Text: tc.params.Prompt,
		})
	}
	for {
		call, err := c.subAgentCall(ctx, tc.params.Agent, sessionID, next.Prompt)
		if err != nil {
			tc.lease.restore(returnable(next.Injections))
		}
		if errors.Is(err, errRefreshSubAgentModels) {
			return errSubAgentRun{msg: "Failed to " + err.Error()}
		}
		if err != nil {
			return err
		}
		// Awaited, so the call's and attempt's contexts govern the run
		// even after it continues past auto-compaction.
		call.Await = true
		call.Injections, call.steering, call.state = next.Injections, tc.lease, &runState{}
		attemptCtx, endAttempt := tc.lease.beginAttempt(ctx)
		result, runErr := tc.params.Agent.Run(attemptCtx, call)
		interrupted := errors.Is(context.Cause(attemptCtx), errSubagentInterrupted)
		endAttempt()
		c.rollUpChildCost(ctx, sessionID, tc.costCall)
		if call.state.acceptedUserID != "" {
			tc.lease.recordDelivered(next.Injections...)
		} else if runErr != nil {
			// The turn never persisted its message, so steers it carried
			// weren't delivered.
			tc.lease.restore(returnable(next.Injections))
		}

		if runErr == nil {
			if steers := tc.lease.finaliseOrTake(); len(steers) > 0 {
				tc.keepReply(result)
				next = SessionAgentCall{Injections: steers}
				continue
			}
			// Finalising now rejects cancels, so one that landed before it
			// still wins.
			if ctx.Err() != nil {
				return tc.failure(ctx, ctx.Err())
			}
			tc.keepReply(result)
			tc.output = strings.Join(tc.replies, "\n\n")
			return nil
		}
		if errors.Is(runErr, errLocalPersistence) {
			return tc.failure(ctx, runErr)
		}
		if ctx.Err() == nil && interrupted {
			next = tc.afterInterrupt(next, call.state.acceptedUserID != "")
			continue
		}
		retry, reason := classifyRunFailure(ctx, runErr)
		if !retry || tc.params.AgentType == "" {
			return tc.failure(ctx, runErr)
		}
		var waited time.Duration
		if networkFailure(runErr) != "" {
			wait := c.networkWaiter(sessionID, c.providerEndpoint(tc.params.Agent), tc.lease.wake)
			if waited, err = wait(ctx); err != nil {
				return tc.failure(ctx, err)
			}
		}
		inj := message.InjectionContent{
			Source: message.InjectionSourceHarness, Kind: message.InjectionKindRetry, Text: transientContinueText,
		}
		if waited > 0 {
			// The outage was the problem, not the call, so this resume
			// is free.
			inj.Reason = fmt.Sprintf("%s, network back after %s", reason, waited.Round(time.Second))
		} else {
			if tc.resumes >= maxTransientResumes {
				return tc.failure(ctx, runErr)
			}
			if err := waitBeforeResume(ctx, tc.lease, withProviderHint(runErr, c.backoffFor(tc.resumes))); err != nil {
				return tc.failure(ctx, err)
			}
			tc.resumes++
			inj.Attempt, inj.MaxAttempts, inj.Reason = tc.resumes, maxTransientResumes, reason
		}
		tc.recoveries = append(tc.recoveries, reason)
		next = tc.injection(inj)
	}
}

// keepReply adds an attempt's reply to the call's result.
func (tc *taskCall) keepReply(result *fantasy.AgentResult) {
	if out := subAgentOutput(result); out != "" {
		tc.replies = append(tc.replies, out)
	}
}

// waitBeforeResume waits out a retry backoff. An interrupt ends the wait
// early; cancelling the call ends it with the call's error.
func waitBeforeResume(ctx context.Context, lease *subagentLease, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-lease.wake:
		return nil
	case <-timer.C:
		return nil
	}
}

// returnedOnFailure reports whether inj goes back to the lease when the
// attempt carrying it fails to deliver it: a human steer or an
// orchestrator follow-up. Others are the call's own and are rebuilt.
func returnedOnFailure(inj message.InjectionContent) bool {
	return inj.Source == message.InjectionSourceHuman || inj.Kind == message.InjectionKindFollowUp
}

// returnable returns the injections that go back to the lease when they
// aren't delivered.
func returnable(injections []message.InjectionContent) []message.InjectionContent {
	var back []message.InjectionContent
	for _, inj := range injections {
		if returnedOnFailure(inj) {
			back = append(back, inj)
		}
	}
	return back
}

// injection returns a run that starts with inj, recorded against the call.
func (tc *taskCall) injection(inj message.InjectionContent) SessionAgentCall {
	inj.CallID = tc.id
	return SessionAgentCall{Injections: []message.InjectionContent{inj}}
}

// afterInterrupt returns the run that continues the call after
// interrupt+steer. If the interrupted attempt never saved its message, the
// call starts that message again, without its human steers, which went
// back to the lease and reach the first step boundary. Otherwise it runs
// the human's pending steers, or a harness continue when the cancelled
// attempt had already delivered them.
func (tc *taskCall) afterInterrupt(interrupted SessionAgentCall, accepted bool) SessionAgentCall {
	if !accepted {
		rest := slices.DeleteFunc(slices.Clone(interrupted.Injections), returnedOnFailure)
		if len(interrupted.Injections) == 0 || len(rest) > 0 {
			return SessionAgentCall{Prompt: interrupted.Prompt, Injections: rest}
		}
	}
	if steers := tc.lease.takePending(); len(steers) > 0 {
		return SessionAgentCall{Injections: steers}
	}
	return tc.injection(message.InjectionContent{
		Source: message.InjectionSourceHarness, Kind: message.InjectionKindContinue, Text: subagentInterruptedText,
	})
}

// failure returns the tool error for a call that ended with err.
func (tc *taskCall) failure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		cause := context.Cause(ctx)
		switch {
		case errors.Is(cause, errCancelledByHuman):
			return errSubAgentRun{msg: "Subagent cancelled by human.", cause: cause}
		case errors.Is(cause, errAnvilExiting):
			return errSubAgentRun{msg: interruptedText(tc.handle), cause: cause}
		}
		return errSubAgentRun{msg: "Subagent cancelled by parent or run cancel.", cause: cause}
	}
	msg := fmt.Sprintf("Failed to generate response: %s", err)
	if attempts := len(tc.recoveries) + 1; attempts > 1 {
		msg += fmt.Sprintf(" (after %d attempts)", attempts)
	}
	return errSubAgentRun{msg: msg}
}

// recoveryLine summarises the transient failures a successful call
// recovered from, or returns "" when there were none.
func (tc *taskCall) recoveryLine() string {
	n := len(tc.recoveries)
	if n == 0 {
		return ""
	}
	noun := "failure"
	if n > 1 {
		noun = "failures"
	}
	return fmt.Sprintf("recovered after %d transient %s: %s", n, noun, strings.Join(tc.recoveries, ", "))
}

// injectionSummary lists what was injected into the child during the call.
// The orchestrator's own resume prompt is left out; its follow-ups aren't.
// The list comes from what the call persisted, not from the model's
// context, so compaction can't drop entries.
func injectionSummary(delivered []message.InjectionContent) string {
	var lines []string
	for _, inj := range delivered {
		if inj.Kind != message.InjectionKindResume {
			lines = append(lines, "- "+injectionSummaryLine(inj))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "Injected during this run:\n" + strings.Join(lines, "\n")
}

func injectionSummaryLine(inj message.InjectionContent) string {
	switch inj.Kind {
	case message.InjectionKindInterruptSteer:
		return "human (interrupt+steer): " + inj.Text
	case message.InjectionKindRetry:
		if inj.Attempt == 0 {
			return "harness: resumed after " + inj.Reason
		}
		return fmt.Sprintf("harness: resumed after %s (retry %d/%d)", inj.Reason, inj.Attempt, inj.MaxAttempts)
	case message.InjectionKindContinue:
		return "harness: continued after an interrupt"
	case message.InjectionKindDiagramFix:
		return "harness: asked to fix diagrams that don't render"
	case message.InjectionKindSteer:
		return "human (steer): " + inj.Text
	case message.InjectionKindFollowUp:
		return "orchestrator (follow-up): " + inj.Text
	default:
		// An unknown kind is labelled by its source, so nothing passes as
		// a human message.
		return fmt.Sprintf("%s: %s", inj.Source, inj.Text)
	}
}

// handBackSteers queues the accepted steers a call ended without
// delivering, so the human gets their text back, and tells the UI.
func (c *coordinator) handBackSteers(rootID, childID string, undelivered []message.InjectionContent, callErr error) {
	var texts []string
	for _, inj := range undelivered {
		texts = append(texts, inj.Text)
	}
	reason := "The subagent finished before it could read your message."
	if callErr != nil {
		reason = "The subagent's task call ended before it could read your message: " + callErr.Error()
	}
	returned := SubagentSteersReturned{RootSessionID: rootID, SessionID: childID, Steers: texts, Reason: reason}
	c.returnedMu.Lock()
	c.returned = append(c.returned, returned)
	if over := len(c.returned) - maxReturnedSteers; over > 0 {
		// Steers for sessions nobody reopens would otherwise pile up.
		slog.Warn("Dropping returned subagent steers nobody took", "count", over)
		c.returned = slices.Delete(c.returned, 0, over)
	}
	c.returnedMu.Unlock()
	// Only a nudge: the steers stay queued until the UI takes them, so a
	// dropped event can't lose them.
	c.subagentBroker().Publish(pubsub.CreatedEvent, returned)
}

// TakeReturnedSteers implements Coordinator.
func (c *coordinator) TakeReturnedSteers(rootSessionID string) []SubagentSteersReturned {
	c.returnedMu.Lock()
	defer c.returnedMu.Unlock()
	var taken, kept []SubagentSteersReturned
	for _, r := range c.returned {
		if r.RootSessionID == rootSessionID {
			taken = append(taken, r)
		} else {
			kept = append(kept, r)
		}
	}
	c.returned = kept
	return taken
}

func (c *coordinator) subagentBroker() *pubsub.Broker[SubagentSteersReturned] {
	c.subagentEventsOnce.Do(func() {
		if c.subagentEvents == nil {
			c.subagentEvents = pubsub.NewBroker[SubagentSteersReturned]()
		}
	})
	return c.subagentEvents
}

// SubscribeSubagentEvents implements Coordinator.
func (c *coordinator) SubscribeSubagentEvents(ctx context.Context) <-chan pubsub.Event[SubagentSteersReturned] {
	return c.subagentBroker().Subscribe(ctx)
}

// SteerSubagent implements Coordinator.
func (c *coordinator) SteerSubagent(childID, text string, interrupt bool) error {
	lease := c.leases.get(childID)
	if lease == nil {
		return errSteerRejected
	}
	return lease.steer(text, interrupt)
}

// CancelSubagent implements Coordinator.
func (c *coordinator) CancelSubagent(childID string) bool {
	lease := c.leases.get(childID)
	if lease == nil {
		return false
	}
	return lease.cancel(errCancelledByHuman)
}

// SubagentRunning implements Coordinator.
func (c *coordinator) SubagentRunning(childID string) bool {
	return c.leases.get(childID) != nil
}

// SubagentPendingSteers implements Coordinator.
func (c *coordinator) SubagentPendingSteers(childID string) []string {
	lease := c.leases.get(childID)
	if lease == nil {
		return nil
	}
	return lease.pendingTexts()
}
