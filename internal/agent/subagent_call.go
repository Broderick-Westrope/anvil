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
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/google/uuid"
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
	ID string
	// RootSessionID is the top-level session the subagent works for,
	// whose editor gets the steers back.
	RootSessionID string
	// SessionID is the subagent's child session.
	SessionID string
	Steers    []string
	// Reason says why the steers weren't delivered.
	Reason string
	// Client is the anvil serve client that sent the steers, "" for this
	// process's own TUI; only it takes them back.
	Client string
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
	// Lead holds the command a new lead was started on, for its leads row.
	Lead session.Lead
	resumeOptions
	afterRestart *restartedCall
}

type restartedCall struct {
	marker *restart.Marker
}

// resumeOptions are what the chief's question and close tools add to a
// resume besides its prompt.
type resumeOptions struct {
	// question, when set, is the answer to or dismissal of a lead question
	// that the prompt delivers.
	question questionDelivery
	// answeredByUser marks a questionID answer the user typed in the
	// lead, rather than the chief's.
	answeredByUser bool
	// closeLead marks a lead_close resume, which closes the lead when it
	// completes, unless a question asked after lastQuestion, the lead's
	// newest when the close started, or one still open keeps it open.
	closeLead    bool
	lastQuestion int64
	jobWake      bool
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
	Jobs     childJobs
}

// inChildSession runs fn in a child session of s.ParentID, creating it
// unless it exists, then rolls the child's new cost up to the parent and
// deals with its surviving background jobs as s.Jobs says. It returns the
// hand-off inventory, the line saying what a lead's close killed, or ""
// when there's nothing to say; a lead that keeps its jobs is settled by
// the caller. Every subagent run, from the task tool or a branch summary,
// goes through here.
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
		mgr := shell.GetBackgroundShellManager()
		switch s.Jobs {
		case keepJobs:
		case killJobs:
			handedOff = killLeadJobs(mgr, c.jobEvents, sessionID)
		default:
			handedOff = handOffSubagentJobs(mgr, c.jobEvents, sessionID, s.ParentID)
		}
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
	// budget counts the call's resumes.
	budget resumeBudget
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
	// childID is the child session once the call's row exists, else "".
	childID string
	// endState is how the call ended, once it has.
	endState session.SubagentCallState
}

// runSubAgent runs a task call in its child session and returns the
// subagent's output as the tool's response. Transient failures resume the
// same child automatically; every response ends with the subagent's
// handle so the caller can resume it.
func (c *coordinator) runSubAgent(ctx context.Context, params subAgentParams) (fantasy.ToolResponse, error) {
	if params.Resume != nil && params.AgentType == config.AgentLead && !params.jobWake {
		c.leadJobWakes.reset(params.Resume.SessionID)
	}
	ignoredBackground := false
	if params.Background {
		available, err := c.backgroundAvailable(ctx, params.SessionID)
		if err != nil && params.AgentType == config.AgentLead {
			// A lead in the foreground would hold the chief, and a close
			// there never marks the lead closed.
			return fantasy.ToolResponse{}, err
		}
		if available {
			return c.runSubAgentInBackground(ctx, params)
		}
		ignoredBackground = true
	}
	tc, child, kind := c.newTaskCall(params)

	callCtx, cancelCall := context.WithCancelCause(ctx)
	defer cancelCall(nil)
	lease, refusal, err := c.acquireOrFollowUp(ctx, tc, child.ID, cancelCall)
	if err != nil {
		return fantasy.ToolResponse{}, err
	}
	if lease == nil {
		return refusal, nil
	}
	defer func() {
		c.leases.release(lease)
		c.callReleased(tc)
	}()
	tc.lease = lease

	handedOff, runErr := c.inChildSession(callCtx, child, func(ctx context.Context, sessionID string) error {
		if err := c.recordTaskCall(ctx, tc, sessionID, kind); err != nil {
			return err
		}
		return c.runTaskAttempts(ctx, tc, sessionID)
	})
	c.finaliseLease(ctx, tc, runErr)
	resp, err := tc.response(runErr, handedOff)
	tc.endState = backgroundState(runErr, resp)
	if tc.childID != "" && !errors.Is(runErr, ErrRestarting) {
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), subagentCostTimeout)
		finishErr := c.sessions.FinishSubagentCall(finishCtx, tc.id)
		if finishErr != nil {
			slog.Warn("Failed to record the end of a task call", "call", tc.id, "error", finishErr)
		} else {
			c.publishCall(tc.id, tc.childID, tc.params.SessionID, tc.endState)
		}
		cancel()
	}
	if err == nil && ignoredBackground {
		resp.Content = foregroundNote + "\n\n" + resp.Content
	}
	return resp, err
}

// newTaskCall describes the call params asks for and the child session it
// runs in.
func (c *coordinator) newTaskCall(params subAgentParams) (*taskCall, childSession, session.SubagentCallKind) {
	callID := c.sessions.CreateAgentToolSessionID(params.AgentMessageID, params.ToolCallID)
	child := childSession{
		ID: callID, ParentID: params.SessionID, Title: params.SessionTitle, OnCreate: params.OnSession,
	}
	if params.closeLead {
		child.Jobs = killJobs
	}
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
// building its result is waited for, so the resume runs once it ends. A
// resume refused for a reason its callers match is returned as a
// *resumeRefused error.
func (c *coordinator) acquireOrFollowUp(ctx context.Context, tc *taskCall, childID string, cancelCall context.CancelCauseFunc) (*subagentLease, fantasy.ToolResponse, error) {
	for {
		lease, err := c.leases.acquire(childID, tc.params.SessionID, tc.id, cancelCall)
		if err == nil {
			lease.onSteersDelivered = c.leadSteersNotice(tc, childID)
			if tc.params.Resume != nil {
				if err := c.checkResumable(ctx, *tc.params.Resume); err != nil {
					c.leases.release(lease)
					return nil, fantasy.ToolResponse{}, err
				}
			}
			c.requeueUnread(lease, tc.params.closeLead)
			return lease, fantasy.ToolResponse{}, nil
		}
		if tc.params.Resume == nil {
			// A new call's child session is its own, so only a repeated
			// tool call ID gets here.
			return nil, fantasy.NewTextErrorResponse("This task call is already running."), nil
		}
		// A lease released since the acquire leaves nothing to wait for, so
		// the next acquire takes the child.
		running := c.leases.get(childID)
		if running != nil && (tc.params.closeLead || tc.params.jobWake) {
			// A lead that started since lead_close checked it would read
			// the close prompt as a follow-up and stay open; a running lead
			// reads its job's notice at its next step without a wake.
			return nil, fantasy.ToolResponse{}, &resumeRefused{
				err: ErrLeadRunning, text: fmt.Sprintf("Lead %s is running; retry once its result arrives.", tc.handle), handle: tc.handle,
			}
		}
		if running != nil {
			from := SteerFromChief
			if tc.params.answeredByUser {
				from = SteerFromUserAnswer
			}
			if running.followUpAnswer(tc.params.Prompt, tc.params.question, from) == nil {
				return nil, withDelivery(fantasy.NewTextResponse(fmt.Sprintf(
					"Subagent %s is still running, so your message was queued for it. It reads the message at its next step, and its result will show what it did with it.\n\nsubagent_id: %s",
					tc.handle, tc.handle)), TaskDeliveryQueued, childID), nil
			}
			if tc.params.question.id != 0 {
				return nil, fantasy.ToolResponse{}, &resumeRefused{
					err: ErrLeadFinishing, handle: tc.handle,
					text: fmt.Sprintf("Lead %s is finishing its call; retry once its result arrives.", tc.handle),
				}
			}
			select {
			case <-running.done:
			case <-ctx.Done():
				return nil, fantasy.NewTextErrorResponse("Cancelled while waiting for subagent " + tc.handle + " to finish."), nil
			case <-time.After(followUpFinalisingWait):
				return nil, fantasy.NewTextErrorResponse(fmt.Sprintf(
					"Subagent %s is finishing; resume it after its result arrives.\n\nsubagent_id: %s", tc.handle, tc.handle)), nil
			}
		}
	}
}

// resumeRefused is a resume refused for a reason its callers report two
// ways: err, which errors.Is matches (ErrLeadClosed, ErrLeadFinishing,
// ErrRunningElsewhere), for the user, and text for the model.
type resumeRefused struct {
	err error
	// text says why for the model; handle is the subagent refused.
	text   string
	handle string
}

func (r *resumeRefused) Error() string { return r.err.Error() }

func (r *resumeRefused) Unwrap() error { return r.err }

// refusedAsText renders a refused resume in err as the tool's response,
// ending with the subagent's handle, and passes anything else through.
func refusedAsText(resp fantasy.ToolResponse, err error) (fantasy.ToolResponse, error) {
	var refused *resumeRefused
	if errors.As(err, &refused) {
		return fantasy.NewTextErrorResponse(refused.text + "\n\nsubagent_id: " + refused.handle), nil
	}
	return resp, err
}

// toolRefusal is a refusal a tool returns as its text.
type toolRefusal struct {
	text string
	kind error
}

func (r *toolRefusal) Error() string { return r.text }

func (r *toolRefusal) Unwrap() error { return r.kind }

// refusalAsText renders a *toolRefusal in err as the tool's response, and
// returns anything else as the error.
func refusalAsText(err error) (fantasy.ToolResponse, error) {
	var refused *toolRefusal
	if errors.As(err, &refused) {
		return fantasy.NewTextErrorResponse(refused.text), nil
	}
	return fantasy.ToolResponse{}, err
}

// checkResumable refuses resuming sub with a *resumeRefused when it's a
// closed lead, or one that can't be looked up, or another live process
// runs it. It's checked once the resume holds the lease, so a close that
// ended while it waited is seen.
func (c *coordinator) checkResumable(ctx context.Context, sub session.Subagent) error {
	if sub.AgentType == config.AgentLead {
		lead, ok, err := c.sessions.GetLead(ctx, sub.SessionID)
		if err != nil {
			return &resumeRefused{
				err: fmt.Errorf("check whether lead %s is closed: %w", sub.Handle, err), handle: sub.Handle,
				text: fmt.Sprintf("Couldn't check whether lead %s is closed: %s. Try again.", sub.Handle, err),
			}
		}
		if ok && lead.ClosedAt != 0 {
			return &resumeRefused{
				err: ErrLeadClosed, handle: sub.Handle,
				text: fmt.Sprintf("Lead %s is closed and can't be resumed. Start a new lead, briefed from the topic docs and what you need of this one's session (session_read).", sub.Handle),
			}
		}
	}
	return c.runningElsewhere(ctx, sub.SessionID, sub.Handle)
}

// runningElsewhere refuses resuming handle's child with a *resumeRefused
// when a live Anvil process other than this one may be running a
// background call in it, which this process's leases can't see.
func (c *coordinator) runningElsewhere(ctx context.Context, childID, handle string) error {
	calls, err := c.sessions.ListPendingBackgroundCalls(ctx)
	if err != nil {
		return &resumeRefused{
			err: fmt.Errorf("check whether another Anvil process runs subagent %s: %w", handle, err), handle: handle,
			text: fmt.Sprintf("Couldn't check whether another Anvil process is running subagent %s: %s. Try again.", handle, err),
		}
	}
	for _, call := range calls {
		if call.SessionID == childID && call.State == session.SubagentCallRunning &&
			call.InstanceID != c.instanceID && !jobstore.InstanceDead(call.InstanceID, call.Pid, call.InstanceStartToken, jobstore.HeartbeatUnknown, c.instanceID) {
			return &resumeRefused{
				err: ErrRunningElsewhere, handle: handle,
				text: fmt.Sprintf("Subagent %s is running in the background in another Anvil process; resume it there, or after its result arrives.", handle),
			}
		}
	}
	return nil
}

// finaliseLease stops the call taking messages. Human steers it never
// delivered go back to the human; follow-ups are listed in its result.
func (c *coordinator) finaliseLease(ctx context.Context, tc *taskCall, callErr error) {
	var steers []queuedInjection
	var toChief []queuedInjection
	var unreadPlain []string
	unread := []questionDelivery{tc.params.question}
	for _, q := range tc.lease.finalise() {
		switch {
		case q.inj.Kind == message.InjectionKindFollowUp && q.inj.QuestionID == 0:
			tc.unreadFollowUps = append(tc.unreadFollowUps, q.inj.Text)
			unreadPlain = append(unreadPlain, q.inj.Text)
		case q.inj.Kind == message.InjectionKindFollowUp:
			tc.unreadFollowUps = append(tc.unreadFollowUps, q.inj.Text)
			unread = append(unread, questionDelivery{id: q.inj.QuestionID, sentAt: q.inj.QuestionSentAt})
		case q.toChief:
			toChief = append(toChief, q)
		default:
			steers = append(steers, q)
		}
	}
	c.keepUnread(tc.lease.childID, unreadPlain)
	c.returnAnswers(ctx, unread)
	for _, q := range toChief {
		c.forwardToChief(ctx, tc.params.SessionID, tc.handle, q.inj.Text, q.untyped)
	}
	if len(steers) > 0 {
		root := cmp.Or(tools.GetRootSessionFromContext(ctx), tc.params.SessionID)
		c.handBackQueued(root, tc.lease.childID, steers, callErr)
	}
}

// keepUnread keeps follow-ups a call never delivered to childID for the
// subagent's next call, which reads them first; a drain carries them.
func (c *coordinator) keepUnread(childID string, texts []string) {
	if len(texts) == 0 {
		return
	}
	c.unreadMu.Lock()
	defer c.unreadMu.Unlock()
	if c.unread == nil {
		c.unread = make(map[string][]string)
	}
	c.unread[childID] = append(c.unread[childID], texts...)
}

// requeueUnread queues the follow-ups the subagent's last call never
// delivered on its new lease, or drops them for a lead's close, which
// supersedes them.
func (c *coordinator) requeueUnread(lease *subagentLease, closeLead bool) {
	unread := c.takeUnread(lease.childID)
	if closeLead {
		return
	}
	for _, text := range unread {
		// A new lease isn't finalising, so this can't fail.
		_ = lease.followUp(text)
	}
}

func (c *coordinator) takeUnread(childID string) []string {
	c.unreadMu.Lock()
	defer c.unreadMu.Unlock()
	texts := c.unread[childID]
	delete(c.unread, childID)
	return texts
}

func (c *coordinator) handBackQueued(rootID, childID string, steers []queuedInjection, callErr error) {
	var clients []string
	byClient := map[string][]string{}
	for _, q := range steers {
		if q.inj.Kind == message.InjectionKindFollowUp {
			continue
		}
		if _, ok := byClient[q.client]; !ok {
			clients = append(clients, q.client)
		}
		byClient[q.client] = append(byClient[q.client], q.inj.Text)
	}
	for _, client := range clients {
		c.handBackSteers(rootID, childID, byClient[client], callErr, client)
	}
}

// response is the tool response of a call that ended with err, having
// handed handedOff to its parent. Every response ends with the subagent's
// handle, when it has one, so the caller can resume it.
func (tc *taskCall) response(err error, handedOff string) (fantasy.ToolResponse, error) {
	if errors.Is(err, ErrRestarting) {
		resp := fantasy.NewTextResponse(restartedCallText)
		if tc.handle != "" {
			resp.Content += handleLine + tc.handle
		}
		return fantasy.ToolResponse{}, &stoppedCall{resp: resp}
	}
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
		resp.Content += "\n\n" + unreadFollowUpsHeader + "\n- " + strings.Join(tc.unreadFollowUps, "\n- ")
	}
	if tc.handle != "" {
		resp.Content += handleLine + tc.handle
	}
	return resp, nil
}

// The openings of the sections response appends to the subagent's output,
// each after a blank line.
const (
	recoveredPrefix       = "recovered after "
	injectedHeader        = "Injected during this run:"
	unreadFollowUpsHeader = "Follow-ups the subagent never read (it reads them when resumed):"
	handleLine            = "\n\nsubagent_id: "
)

var appendedSections = []string{
	"\n\n" + recoveredPrefix,
	"\n\n" + jobevents.JobsBlockOpen,
	"\n\n" + killedWithClose,
	"\n\n" + injectedHeader,
	"\n\n" + unreadFollowUpsHeader,
	handleLine,
}

// ReportText is the subagent's own report in a background call's stored
// result: its notice's body up to the first section Anvil appended, which
// may quote steers, follow-ups and jobs the subagent didn't write.
func ReportText(result string) string {
	body := jobevents.SubagentResultBody(result)
	end := len(body)
	for _, opening := range appendedSections {
		if i := strings.Index(body, opening); i >= 0 {
			end = min(end, i)
		}
	}
	return body[:end]
}

// recordTaskCall stores a new subagent's identity, and every call's link
// to its child session, before the child's first step.
func (c *coordinator) recordTaskCall(ctx context.Context, tc *taskCall, sessionID string, kind session.SubagentCallKind) error {
	if tc.params.AgentType == "" {
		return nil
	}
	link := session.SubagentCall{ID: tc.id, SessionID: sessionID, Kind: kind}
	if tc.background {
		link.Background, link.State, link.InstanceID, link.Pid = true, session.SubagentCallRunning, c.instanceID, os.Getpid()
		link.InstanceStartToken = jobstore.SelfStartToken
	}
	// A new lead's identity and first call are stored in one transaction.
	newLead := tc.params.Resume == nil && tc.params.AgentType == config.AgentLead
	if tc.params.Resume == nil {
		model := tc.params.Agent.Model().ModelCfg
		var preferred string
		if newLead {
			preferred = leadHandle(tc.params.SessionTitle)
		}
		sub := session.Subagent{
			SessionID:       sessionID,
			ParentSessionID: tc.params.SessionID,
			Handle:          preferred,
			Origin:          session.SubagentOriginTask,
			AgentType:       tc.params.AgentType,
			Depth:           tc.params.Depth,
			Provider:        model.Provider,
			Model:           model.Model,
		}
		var err error
		if newLead {
			lead := tc.params.Lead
			lead.ChiefSessionID = tc.params.SessionID
			lead.Asked = c.leadAsked(ctx)
			sub, err = c.sessions.CreateLeadSubagent(ctx, sub, lead, link)
		} else {
			sub, err = c.sessions.CreateSubagent(ctx, sub)
		}
		if err != nil {
			return fmt.Errorf("store subagent identity: %w", err)
		}
		tc.handle = sub.Handle
	}
	if !newLead && tc.params.afterRestart == nil {
		if err := c.sessions.CreateSubagentCall(ctx, link); err != nil {
			return fmt.Errorf("link task call to subagent: %w", err)
		}
	}
	tc.childID = sessionID
	c.publishCall(tc.id, sessionID, tc.params.SessionID, session.SubagentCallRunning)
	return nil
}

// runTaskAttempts runs the subagent until it finishes with no steers left
// to deliver, resuming it after interrupts and transient failures. Each
// attempt continues the same child session with a new message: the
// orchestrator's prompt, a human steer, or the harness's continue.
func (c *coordinator) runTaskAttempts(ctx context.Context, tc *taskCall, sessionID string) error {
	if tc.params.AgentType == config.AgentLead {
		// Its specialists inherit the lead's environment through ctx.
		ctx = shell.WithIsolatedEnv(ctx, sessionID)
	}
	next := SessionAgentCall{Prompt: message.EscapeInjectionTags(tc.params.Prompt)}
	var restarted *restart.Marker
	switch {
	case tc.params.afterRestart != nil:
		next = tc.injection(message.InjectionContent{
			Source: message.InjectionSourceHarness, Kind: message.InjectionKindRestart, Text: restartContinueText,
		})
		restarted = tc.params.afterRestart.marker
	case tc.params.Resume != nil:
		next = tc.injection(message.InjectionContent{
			Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, Text: tc.params.Prompt,
			QuestionID: tc.params.question.id, QuestionSentAt: tc.params.question.sentAt,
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
		call.restarted, restarted = restarted, nil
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
		netWait := c.networkWaiter(sessionID, c.agentEndpoint(tc.params.Agent), tc.lease.wake)
		inj, err := c.nextResume(ctx, runErr, reason, &tc.budget, netWait, c.announcedBackoff(sessionID, tc.lease.waitBeforeResume))
		if err != nil {
			return tc.failure(ctx, err)
		}
		tc.recoveries = append(tc.recoveries, reason)
		next = tc.injection(inj)
	}
}

// tookUserInput says whether the call took the user's input: his answer it
// was resumed with, or a message or answer of his it delivered. A call
// continued after a restart can't tell what it took before, so it says it
// did.
func (tc *taskCall) tookUserInput() bool {
	return tc.params.answeredByUser || tc.params.afterRestart != nil || tc.lease.tookUserInput()
}

// keepReply adds an attempt's reply to the call's result.
func (tc *taskCall) keepReply(result *fantasy.AgentResult) {
	if out := subAgentOutput(result); out != "" {
		tc.replies = append(tc.replies, out)
	}
}

// waitBeforeResume waits out a retry backoff. An interrupt ends the wait
// early with errWaitInterrupted; cancelling the call ends it with the
// call's error.
func (lease *subagentLease) waitBeforeResume(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-lease.wake:
		return errWaitInterrupted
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

func (tc *taskCall) failure(ctx context.Context, err error) error {
	if errors.Is(err, ErrRestarting) {
		return ErrRestarting
	}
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
	return recoveredPrefix + fmt.Sprintf("%d transient %s: %s", n, noun, strings.Join(tc.recoveries, ", "))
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
	return injectedHeader + "\n" + strings.Join(lines, "\n")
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
	case message.InjectionKindRestart:
		return "harness: continued after an Anvil restart"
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
func (c *coordinator) handBackSteers(rootID, childID string, texts []string, callErr error, client string) {
	reason := "The subagent finished before it could read your message."
	if callErr != nil {
		reason = "The subagent's task call ended before it could read your message: " + callErr.Error()
	}
	c.returnSteers(SubagentSteersReturned{ID: uuid.NewString(), RootSessionID: rootID, SessionID: childID, Steers: texts, Reason: reason, Client: client})
}

func (c *coordinator) returnSteers(returned SubagentSteersReturned) {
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

func (c *coordinator) TakeReturnedSteers(rootSessionID string) []SubagentSteersReturned {
	return c.takeReturned(rootSessionID, func(r SubagentSteersReturned) bool { return r.Client == LocalClient })
}

func (c *coordinator) AckReturnedSteers(rootSessionID, client string, ids []string) []SubagentSteersReturned {
	return c.takeReturned(rootSessionID, func(r SubagentSteersReturned) bool { return r.Client == client && slices.Contains(ids, r.ID) })
}

func (c *coordinator) takeReturned(rootSessionID string, pick func(SubagentSteersReturned) bool) []SubagentSteersReturned {
	c.returnedMu.Lock()
	var taken, kept []SubagentSteersReturned
	for _, r := range c.returned {
		if r.RootSessionID == rootSessionID && pick(r) {
			taken = append(taken, r)
		} else {
			kept = append(kept, r)
		}
	}
	c.returned = kept
	c.returnedMu.Unlock()
	if len(taken) > 0 {
		c.subagentBroker().Publish(pubsub.UpdatedEvent, SubagentSteersReturned{RootSessionID: rootSessionID})
	}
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
	return c.SteerSubagentFrom(childID, text, interrupt, LocalClient)
}

func (c *coordinator) SteerSubagentFrom(childID, text string, interrupt bool, client string) error {
	lease := c.leases.get(childID)
	if lease == nil {
		return errSteerRejected
	}
	return lease.steer(text, interrupt, steerSender{client: client})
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

// SubagentQueuedMessages implements Coordinator.
func (c *coordinator) SubagentQueuedMessages(childID string) []PendingSteer {
	lease := c.leases.get(childID)
	if lease == nil {
		return nil
	}
	return lease.queued()
}

// RemoveSubagentSteer implements Coordinator.
func (c *coordinator) RemoveSubagentSteer(childID, id string) error {
	_, err := c.TakeBackSubagentSteerFrom(childID, id, LocalClient)
	return err
}

func (c *coordinator) RemoveSubagentSteerFrom(childID, id, client string) error {
	_, err := c.TakeBackSubagentSteerFrom(childID, id, client)
	return err
}

// TakeBackSubagentSteer implements Coordinator.
func (c *coordinator) TakeBackSubagentSteer(childID, id string) (string, error) {
	return c.TakeBackSubagentSteerFrom(childID, id, LocalClient)
}

// TakeBackSubagentSteerFrom takes back a steer only its sender, client,
// may take.
func (c *coordinator) TakeBackSubagentSteerFrom(childID, id, client string) (string, error) {
	lease := c.leases.get(childID)
	if lease == nil {
		return "", ErrSteerDelivered
	}
	return lease.takeBack(id, client)
}
