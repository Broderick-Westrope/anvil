package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// toolResultMessageID returns the ID of the tool message holding the
// result of the tool call toolCallID.
func toolResultMessageID(t *testing.T, env fakeEnv, sessionID, toolCallID string) string {
	t.Helper()
	msgs, err := env.messages.List(t.Context(), sessionID)
	require.NoError(t, err)
	for _, m := range msgs {
		for _, r := range m.ToolResults() {
			if r.ToolCallID == toolCallID {
				return m.ID
			}
		}
	}
	t.Fatalf("no tool result for %s", toolCallID)
	return ""
}

// backgroundTaskTool is a task tool whose call stores a finished
// background call row, as a real background task call would, and reports
// its ID through started.
func backgroundTaskTool(t *testing.T, env fakeEnv, parentID string, started chan<- string) fantasy.AgentTool {
	return fantasy.NewAgentTool(TaskToolName, "Test task tool.",
		func(ctx context.Context, _ struct{}, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			messageID, _ := ctx.Value(tools.MessageIDContextKey).(string)
			id := finishedBackgroundCall(t, env, parentID, session.AgentToolSessionID(messageID, call.ID), "- Subagent fixer-1 completed:\n  found it")
			started <- id
			return fantasy.NewTextResponse("Started subagent fixer-1 in the background."), nil
		})
}

func TestABackgroundTaskCallStartsAtItsToolResult(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	started := make(chan string, 1)
	model := &scriptedModel{toolName: TaskToolName, toolSteps: 1}

	require.NoError(t, runJobEventsSession(t, jobEventsAgent(env, env.messages, model, store, backgroundTaskTool(t, env, sess.ID, started)), sess.ID))

	callID := <-started
	starts, err := env.sessions.PendingStarts(t.Context(), sess.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{callID: toolResultMessageID(t, env, sess.ID, "call_0")}, starts)
}

func TestABackgroundBashJobStartsAtItsToolResult(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	key, err := db.New(env.conn).CreateBackgroundJob(t.Context(), db.CreateBackgroundJobParams{
		SessionID: sess.ID, Origin: "explicit", Command: "sleep 9", WorkingDir: "/tmp", StartedAt: 1, InstanceID: "inst",
	})
	require.NoError(t, err)
	jobID := jobstore.FormatID(key)
	bash := fantasy.NewAgentTool(tools.BashToolName, "Test bash tool.",
		func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.WithResponseMetadata(fantasy.NewTextResponse("running as "+jobID), tools.BashResponseMetadata{Background: true, ShellID: jobID}), nil
		})
	store, _ := newJobEventsStore()
	model := &scriptedModel{toolName: tools.BashToolName, toolSteps: 1}

	require.NoError(t, runJobEventsSession(t, jobEventsAgent(env, env.messages, model, store, bash), sess.ID))

	starts, err := env.sessions.PendingStarts(t.Context(), sess.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{jobID: toolResultMessageID(t, env, sess.ID, "call_0")}, starts)
}

// noticeFixture is a parent session with a plain first turn, then turn A,
// which starts a background task call that has finished but isn't yet
// queued.
type noticeFixture struct {
	env     fakeEnv
	store   *jobevents.Store
	session string
	callID  string
	// beforeA is the last message of the first turn, and afterA of turn A.
	beforeA, afterA string
}

const branchResult = "- Subagent fixer-1 completed:\n  found it"

func newNoticeFixture(t *testing.T) noticeFixture {
	t.Helper()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	f := noticeFixture{env: env, store: store, session: sess.ID}

	f.run(t, "hello", &scriptedModel{})
	f.beforeA = f.leaf(t)
	started := make(chan string, 1)
	model := &scriptedModel{toolName: TaskToolName, toolSteps: 1}
	_, err = jobEventsAgent(env, env.messages, model, store, backgroundTaskTool(t, env, sess.ID, started)).Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "turn A", NonInteractive: true})
	require.NoError(t, err)
	f.callID = <-started
	f.afterA = f.leaf(t)
	return f
}

func (f noticeFixture) leaf(t *testing.T) string {
	t.Helper()
	sess, err := f.env.sessions.Get(t.Context(), f.session)
	require.NoError(t, err)
	return sess.LeafMessageID
}

func (f noticeFixture) moveTo(t *testing.T, leaf string) {
	t.Helper()
	require.NoError(t, f.env.sessions.MoveLeaf(t.Context(), f.session, leaf))
}

// finish queues the background call's result, as its end would.
func (f noticeFixture) finish() {
	f.store.AddChildResult(jobevents.ChildResult{CallID: f.callID, SessionID: f.session, Text: branchResult, Wake: jobevents.WakeFree})
}

// run sends prompt on the current branch and returns the model's prompts.
func (f noticeFixture) run(t *testing.T, prompt string, model *scriptedModel) [][]fantasy.Message {
	t.Helper()
	return f.runWith(t, SessionAgentCall{Prompt: prompt}, f.env.messages, model)
}

// runAfterFailedCarry sends prompt as the turn after a carry at navigation
// failed.
func (f noticeFixture) runAfterFailedCarry(t *testing.T, prompt string, messages message.Service, model *scriptedModel) [][]fantasy.Message {
	t.Helper()
	return f.runWith(t, SessionAgentCall{Prompt: prompt, state: &runState{carryMissed: true}}, messages, model)
}

func (f noticeFixture) runWith(t *testing.T, call SessionAgentCall, messages message.Service, model *scriptedModel) [][]fantasy.Message {
	t.Helper()
	call.SessionID, call.NonInteractive = f.session, true
	_, err := jobEventsAgent(f.env, messages, model, f.store).Run(t.Context(), call)
	require.NoError(t, err)
	return model.prompts
}

func TestAResultIsHeldFromABranchThatDidNotStartIt(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.moveTo(t, f.beforeA)
	f.finish()

	prompts := f.run(t, "something else", &scriptedModel{})
	require.Empty(t, childResultNotices(prompts[0]))
	require.True(t, f.store.HasChildResult(f.callID), "it waits for the branch that started it")

	f.moveTo(t, f.afterA)
	prompts = f.run(t, "carry on", &scriptedModel{})
	require.Len(t, childResultNotices(prompts[0]), 1)
}

func TestAHeldResultDoesNotWakeTheSession(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.moveTo(t, f.beforeA)
	f.finish()

	model := &dispatchModel{}
	_, err := wakeAgentWith(f.env, model, f.store, false).RunWake(dispatchCtx(t), SessionAgentCall{SessionID: f.session, NonInteractive: true}, allowWake)
	require.ErrorIs(t, err, ErrWakeNotAllowed)
	require.Zero(t, model.promptCount())
	require.Equal(t, f.beforeA, f.leaf(t), "nothing is written on the branch")
}

func TestADeliveredNoticeRecordsItsSources(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.finish()
	f.run(t, "carry on", &scriptedModel{})

	msgs, err := f.env.messages.List(t.Context(), f.session)
	require.NoError(t, err)
	var got []message.NoticeSourcesContent
	for _, m := range msgs {
		if sources, ok := m.NoticeSources(); ok {
			got = append(got, sources)
		}
	}
	require.Equal(t, []message.NoticeSourcesContent{{Sources: []message.NoticeSource{{
		ID: f.callID, Start: toolResultMessageID(t, f.env, f.session, "call_0"), Kind: message.NoticeSourceResult, Text: branchResult,
	}}}}, got)
}

// carry runs the coordinator's carry for the session's current leaf.
func (f noticeFixture) carry(t *testing.T) string {
	t.Helper()
	c, _ := newReloadTestCoordinator(t, f.env)
	c.jobEvents = f.store
	leaf, err := c.CarryResults(t.Context(), f.session)
	require.NoError(t, err)
	require.Equal(t, leaf, f.leaf(t))
	return leaf
}

// carriedNotice returns the message, which must be a carried notice.
func (f noticeFixture) carriedNotice(t *testing.T, id string) message.Message {
	t.Helper()
	msg, err := f.env.messages.Get(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, message.MessageTypeJobEvent, msg.MessageType)
	_, ok := msg.NoticeSources()
	require.True(t, ok)
	require.Contains(t, msg.Content().Text, jobevents.CarriedPreamble)
	return msg
}

func (f noticeFixture) messageCount(t *testing.T) int {
	t.Helper()
	msgs, err := f.env.messages.List(t.Context(), f.session)
	require.NoError(t, err)
	return len(msgs)
}

// deliveredOnLaterBranch runs turn B after A, then turn C, during which
// the result arrives, and returns B's and C's last messages.
func (f noticeFixture) deliveredOnLaterBranch(t *testing.T) (afterB, afterC string) {
	t.Helper()
	f.run(t, "turn B", &scriptedModel{})
	afterB = f.leaf(t)
	f.finish()
	prompts := f.run(t, "turn C", &scriptedModel{})
	require.Len(t, childResultNotices(prompts[0]), 1)
	return afterB, f.leaf(t)
}

func TestNavigatingToABranchCarriesAResultDeliveredOnAnother(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	afterB, _ := f.deliveredOnLaterBranch(t)
	f.moveTo(t, afterB)

	leaf := f.carry(t)

	notice := f.carriedNotice(t, leaf)
	require.Equal(t, afterB, notice.ParentMessageID)
	require.Contains(t, notice.Content().Text, "reached another branch")
	require.Contains(t, notice.Content().Text, "found it")
	prompts := f.run(t, "next", &scriptedModel{})
	got := childResultNotices(prompts[0])
	require.Len(t, got, 1, "the next request holds it once")
	require.Contains(t, got[0], childResultMarker)
}

func TestReturningToTheBranchThatHoldsAResultWritesNothing(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	afterB, afterC := f.deliveredOnLaterBranch(t)
	f.moveTo(t, afterB)
	f.carry(t)
	before := f.messageCount(t)

	f.moveTo(t, afterC)
	require.Equal(t, afterC, f.carry(t))
	require.Equal(t, before, f.messageCount(t))
}

func TestNavigatingCarriesAResultHeldForThatBranch(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.moveTo(t, f.beforeA)
	f.finish()
	f.moveTo(t, f.afterA)

	leaf := f.carry(t)

	notice := f.carriedNotice(t, leaf)
	require.Contains(t, notice.Content().Text, "found it")
	require.False(t, f.store.HasChildResult(f.callID))
	call, err := f.env.sessions.GetSubagentCall(t.Context(), f.callID)
	require.NoError(t, err)
	require.NotZero(t, call.NotifiedAt)
}

func TestRevisitingABranchReusesItsCarriedNotice(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	afterB, afterC := f.deliveredOnLaterBranch(t)
	f.moveTo(t, afterB)
	first := f.carry(t)
	before := f.messageCount(t)

	f.moveTo(t, afterC)
	f.carry(t)
	f.moveTo(t, afterB)

	require.Equal(t, first, f.carry(t))
	require.Equal(t, before, f.messageCount(t))
}

func TestABranchWithoutTheStartingToolResultIsCarriedNothing(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.finish()
	f.run(t, "carry on", &scriptedModel{})
	start := toolResultMessageID(t, f.env, f.session, "call_0")
	msg, err := f.env.messages.Get(t.Context(), start)
	require.NoError(t, err)
	f.moveTo(t, msg.ParentMessageID)

	require.Equal(t, msg.ParentMessageID, f.carry(t))
}

func TestTheTurnAfterAFailedCarryCarriesAResultTheBranchMissed(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	afterB, _ := f.deliveredOnLaterBranch(t)
	f.moveTo(t, afterB)

	prompts := f.runAfterFailedCarry(t, "next", f.env.messages, &scriptedModel{})

	got := childResultNotices(prompts[0])
	require.Len(t, got, 1)
	require.Contains(t, got[0], "reached another branch")
	last := prompts[0][len(prompts[0])-1]
	require.Contains(t, textOf(last), "found it", "it follows the user's message")
}

func TestAFailedCarryStopsWakesUntilTheNextTurn(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	c, _ := newReloadTestCoordinator(t, f.env)
	c.jobEvents = f.store
	c.messages = failingCarryMessages{Service: f.env.messages}
	f.moveTo(t, f.beforeA)
	f.finish()
	f.moveTo(t, f.afterA)

	_, err := c.CarryResults(t.Context(), f.session)
	require.ErrorContains(t, err, "disk full")

	_, err = c.RunWake(t.Context(), f.session, allowWake)
	require.ErrorIs(t, err, ErrWakeNotAllowed)
	require.True(t, f.store.HasChildResult(f.callID), "the next turn delivers it")
}

// failingCarryMessages fails to store a carried notice.
type failingCarryMessages struct {
	message.Service
}

func (failingCarryMessages) CreateClaimedAtLeaf(context.Context, string, string, message.CreateMessageParams, message.ClaimFunc) (message.Message, error) {
	return message.Message{}, errors.New("disk full")
}

func TestNavigatingCarriesAHeldShellCompletion(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, owners := newJobEventsStore()
	f := noticeFixture{env: env, store: store, session: sess.ID}
	f.run(t, "hello", &scriptedModel{})
	f.beforeA = f.leaf(t)
	key, err := db.New(env.conn).CreateBackgroundJob(t.Context(), db.CreateBackgroundJobParams{
		SessionID: sess.ID, Origin: "explicit", Command: "make build", WorkingDir: "/tmp", StartedAt: 1, InstanceID: "inst",
	})
	require.NoError(t, err)
	jobID := jobstore.FormatID(key)
	owners.set(jobID, sess.ID)
	bash := fantasy.NewAgentTool(tools.BashToolName, "Test bash tool.",
		func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.WithResponseMetadata(fantasy.NewTextResponse("running as "+jobID), tools.BashResponseMetadata{Background: true, ShellID: jobID}), nil
		})
	_, err = jobEventsAgent(env, env.messages, &scriptedModel{toolName: tools.BashToolName, toolSteps: 1}, store, bash).Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "turn A", NonInteractive: true})
	require.NoError(t, err)
	f.afterA = f.leaf(t)

	f.moveTo(t, f.beforeA)
	store.JobCompleted(completedJob(jobID, sess.ID), "build ok")
	prompts := f.run(t, "elsewhere", &scriptedModel{})
	require.Empty(t, notices(prompts[0]), "the completion is held for turn A's branch")

	f.moveTo(t, f.afterA)
	leaf := f.carry(t)
	notice := f.carriedNotice(t, leaf)
	require.Contains(t, notice.Content().Text, "Job "+jobID)
	require.False(t, store.HasPending(sess.ID, nil))
}

// unlistableMessages fails to list a session's messages by type.
type unlistableMessages struct {
	message.Service
}

func (unlistableMessages) ListByType(context.Context, string, message.MessageType) ([]message.Message, error) {
	return nil, errors.New("disk read failed")
}

func TestAFailedBackstopDoesNotFailTheTurn(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.finish()
	state := &runState{carryMissed: true}
	prompts := f.runWith(t, SessionAgentCall{Prompt: "carry on", state: state}, unlistableMessages{Service: f.env.messages}, &scriptedModel{})

	require.Len(t, childResultNotices(prompts[0]), 1, "ordinary delivery still runs")
	require.True(t, state.backstopFailed, "the next turn tries again")
}

func TestRevisitingReusesACarriedNoticeHoldingOnlyABranchSummary(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	afterB, afterC := f.deliveredOnLaterBranch(t)
	f.moveTo(t, afterB)
	first := f.carry(t)
	_, err := f.env.messages.Create(t.Context(), f.session, message.CreateMessageParams{
		Role: message.User, MessageType: message.MessageTypeBranchSummary, ParentMessageID: first,
		Parts: []message.ContentPart{message.BranchSummaryContent{Summary: "left C", FromID: afterC}},
	})
	require.NoError(t, err)

	f.moveTo(t, afterC)
	f.carry(t)
	f.moveTo(t, afterB)

	require.Equal(t, first, f.carry(t))
}

func TestAJobWithNoRecordedStartIsDeliveredOnAnyBranch(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.moveTo(t, f.beforeA)
	f.store.JobCompleted(completedJob("0FF", f.session), "handed over")

	prompts := f.run(t, "elsewhere", &scriptedModel{})

	require.Len(t, notices(prompts[0]), 1)
}

func TestTheTurnAfterAFailedCarryDeliversWhatItFound(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	c, _ := newReloadTestCoordinator(t, f.env)
	c.jobEvents = f.store
	c.messages = failingCarryMessages{Service: f.env.messages}
	f.moveTo(t, f.beforeA)
	f.finish()
	f.moveTo(t, f.afterA)
	_, err := c.CarryResults(t.Context(), f.session)
	require.ErrorContains(t, err, "disk full")

	prompts := f.run(t, "next", &scriptedModel{})

	require.Len(t, childResultNotices(prompts[0]), 1)
	require.False(t, f.store.HasChildResult(f.callID))
}

func TestABackstopCopyAndADeliveryInOneStepStayOnTheStoredPath(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	afterB, _ := f.deliveredOnLaterBranch(t)
	f.moveTo(t, afterB)
	f.store.JobCompleted(completedJob("0FF", f.session), "done")

	f.runAfterFailedCarry(t, "next", f.env.messages, &scriptedModel{})

	path, err := f.env.messages.GetBranchPath(t.Context(), f.leaf(t))
	require.NoError(t, err)
	var carried, delivered int
	for _, m := range path {
		_, ok := m.NoticeSources()
		switch {
		case !ok:
		case strings.Contains(m.Content().Text, jobevents.CarriedPreamble):
			carried++
		default:
			delivered++
		}
	}
	require.Equal(t, 1, carried)
	require.Equal(t, 1, delivered)
}

func TestANoticeDoesNotRecordAWatchMatchAsASource(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	job := completedJob("00C", f.session)
	f.store.WatchReplaced("00C", 1)
	f.store.PatternMatched(job, 1, "ready")
	f.store.JobCompleted(job, "")

	prompts := f.run(t, "carry on", &scriptedModel{})

	require.Contains(t, notices(prompts[0])[0], "matching your watch")
	msgs, err := f.env.messages.ListByType(t.Context(), f.session, message.MessageTypeJobEvent)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	sources, _ := msgs[0].NoticeSources()
	require.Len(t, sources.Sources, 1, "a match is live progress, never copied to another branch")
	require.Contains(t, sources.Sources[0].Text, "completed")
}

func TestACarryThatLosesTheClaimWritesNothing(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.moveTo(t, f.beforeA)
	f.finish()
	tx, err := f.env.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = f.env.sessions.ClaimSubagentNotices(t.Context(), tx, []string{f.callID}, time.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	f.moveTo(t, f.afterA)
	before := f.messageCount(t)

	require.Equal(t, f.afterA, f.carry(t), "another process delivered it")
	require.Equal(t, before, f.messageCount(t))
	prompts := f.run(t, "next", &scriptedModel{})
	require.Empty(t, childResultNotices(prompts[0]), "nor is it delivered twice later")
}

func TestARetryCarriesTheNoticeItsFirstAttemptLeftBehind(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.finish()
	f.run(t, "turn C", &scriptedModel{})
	msgs, err := f.env.messages.ListByType(t.Context(), f.session, message.MessageTypeJobEvent)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	accepted := msgs[0].ParentMessageID

	prompts := f.runWith(t, SessionAgentCall{Prompt: "turn C", state: &runState{acceptedUserID: accepted}}, f.env.messages, &scriptedModel{})

	got := childResultNotices(prompts[0])
	require.Len(t, got, 1, "the retried request holds it once")
	require.Contains(t, got[0], "found it")
}

func TestAStartBeforeACompactionIsCarried(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	compaction, err := f.env.messages.Create(t.Context(), f.session, message.CreateMessageParams{
		Role: message.User, MessageType: message.MessageTypeCompaction, ParentMessageID: f.afterA,
		Parts: []message.ContentPart{message.CompactionContent{Summary: "earlier work", FirstKeptEntryID: f.afterA}},
	})
	require.NoError(t, err)
	f.moveTo(t, f.beforeA)
	f.finish()
	f.moveTo(t, compaction.ID)

	notice := f.carriedNotice(t, f.carry(t))
	require.Contains(t, notice.Content().Text, "found it")
}

// pathlessMessages fails to read a branch path.
type pathlessMessages struct {
	message.Service
}

func (pathlessMessages) GetBranchPath(context.Context, string) ([]message.Message, error) {
	return nil, errors.New("disk read failed")
}

func TestACarryThatCannotReadThePathStopsWakes(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	c, _ := newReloadTestCoordinator(t, f.env)
	c.jobEvents = f.store
	c.messages = pathlessMessages{Service: f.env.messages}
	f.moveTo(t, f.beforeA)
	f.finish()
	f.moveTo(t, f.afterA)

	_, err := c.CarryResults(t.Context(), f.session)
	require.ErrorContains(t, err, "disk read failed")

	_, err = c.RunWake(t.Context(), f.session, allowWake)
	require.ErrorIs(t, err, ErrWakeNotAllowed)
}

func TestACarryRightAfterARestartCarriesAResultNotYetAdopted(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.moveTo(t, f.afterA)
	c, _ := newReloadTestCoordinator(t, f.env)
	c.jobEvents = f.store
	WithBackgroundTasks(testInstanceID, func() bool { return true })(c)

	leaf, err := c.CarryResults(t.Context(), f.session)

	require.NoError(t, err)
	notice := f.carriedNotice(t, leaf)
	require.Contains(t, notice.Content().Text, "found it")
}

func TestRevisitingReusesACarriedNoticeTheUserReplied(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	afterB, afterC := f.deliveredOnLaterBranch(t)
	f.moveTo(t, afterB)
	first := f.carry(t)
	f.run(t, "thanks", &scriptedModel{})

	f.moveTo(t, afterC)
	f.carry(t)
	f.moveTo(t, afterB)

	require.Equal(t, first, f.carry(t), "moving onto an inner node is ordinary tree navigation")
}

func TestRewindingToJustBeforeADeliveryMovesOntoIt(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.deliveredOnLaterBranch(t)
	msgs, err := f.env.messages.ListByType(t.Context(), f.session, message.MessageTypeJobEvent)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	delivery := msgs[0]
	f.moveTo(t, delivery.ParentMessageID)
	before := f.messageCount(t)

	require.Equal(t, delivery.ID, f.carry(t), "the delivery under the target already lists it")
	require.Equal(t, before, f.messageCount(t))
}

func TestAnOrdinaryTurnDoesNotScanForMissedResults(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.finish()
	messages := &listCountingMessages{Service: f.env.messages}

	prompts := f.runWith(t, SessionAgentCall{Prompt: "carry on"}, messages, &scriptedModel{})

	require.Len(t, childResultNotices(prompts[0]), 1)
	require.Zero(t, messages.lists.Load(), "only a retry or the turn after a failed carry looks for missed results")
}

// listCountingMessages counts ListByType calls.
type listCountingMessages struct {
	message.Service
	lists atomic.Int64
}

func (m *listCountingMessages) ListByType(ctx context.Context, sessionID string, typ message.MessageType) ([]message.Message, error) {
	m.lists.Add(1)
	return m.Service.ListByType(ctx, sessionID, typ)
}

// failedCarryRun records a failed carry on c, runs one user turn whose
// orchestrator does turn, and reports whether the failure is still
// recorded and what the turn was told.
func failedCarryRun(t *testing.T, turn func(call SessionAgentCall) error) (stillFailed, told bool) {
	t.Helper()
	return carryRun(t, true, turn)
}

// carryRun is failedCarryRun, with a failed carry recorded first only
// when failed.
func carryRun(t *testing.T, failed bool, turn func(call SessionAgentCall) error) (stillFailed, told bool) {
	t.Helper()
	c, _ := newReloadTestCoordinator(t, testEnv(t))
	if failed {
		c.carryFailed.Store("s", struct{}{})
	}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		told = call.state.carryMissed
		return agentResultWithText("done"), turn(call)
	}))
	_, _ = c.Run(t.Context(), "s", "hi")
	_, stillFailed = c.carryFailed.Load("s")
	return stillFailed, told
}

func TestATurnThatGetsThroughClearsAFailedCarry(t *testing.T) {
	t.Parallel()
	stillFailed, told := failedCarryRun(t, func(SessionAgentCall) error { return nil })
	require.True(t, told, "the turn's first step carries what the carry missed")
	require.False(t, stillFailed)
}

func TestATurnThatFailsKeepsAFailedCarry(t *testing.T) {
	t.Parallel()
	stillFailed, _ := failedCarryRun(t, func(SessionAgentCall) error { return errors.New("model down") })
	require.True(t, stillFailed)
}

func TestATurnWhoseBackstopFailedKeepsAFailedCarry(t *testing.T) {
	t.Parallel()
	stillFailed, _ := failedCarryRun(t, func(call SessionAgentCall) error {
		call.state.backstopFailed = true
		return nil
	})
	require.True(t, stillFailed)
}

func TestNavigatingToABranchThatDidNotStartAResultLeavesItHeld(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.moveTo(t, f.beforeA)
	f.finish()
	f.run(t, "turn B", &scriptedModel{})
	afterB := f.leaf(t)

	require.Equal(t, afterB, f.carry(t))
	require.True(t, f.store.HasChildResult(f.callID), "it waits for turn A's branch")
}

func TestACarryWithoutAJobEventStoreCarriesNothing(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	c, _ := newReloadTestCoordinator(t, f.env)
	before := f.messageCount(t)

	leaf, err := c.CarryResults(t.Context(), f.session)

	require.NoError(t, err)
	require.Equal(t, f.afterA, leaf)
	require.Equal(t, before, f.messageCount(t))
}

func TestALeadUpdateAheadOfAChildResultLeavesItsSourceRecorded(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	f.store.AddChildResult(jobevents.ChildResult{CallID: "update-1", Kind: jobevents.ResultUpdate, SessionID: f.session, Text: "- You answered q1: main"})
	f.finish()

	f.run(t, "carry on", &scriptedModel{})

	msgs, err := f.env.messages.ListByType(t.Context(), f.session, message.MessageTypeJobEvent)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	sources, _ := msgs[0].NoticeSources()
	require.Len(t, sources.Sources, 1, "an update belongs to no branch")
	require.Equal(t, f.callID, sources.Sources[0].ID)
}

// craftedTree is a session whose path runs u, start, a notice on the
// path listing X, then the leaf; beside the on-path notice sits another
// branch's notice listing X, Y and W, all started at start.
type craftedTree struct {
	f    noticeFixture
	leaf string
}

func newCraftedTree(t *testing.T) craftedTree {
	t.Helper()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Crafted", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	f := noticeFixture{env: env, store: store, session: sess.ID}
	add := func(parent string, typ message.MessageType, parts ...message.ContentPart) string {
		m, err := env.messages.Create(t.Context(), sess.ID, message.CreateMessageParams{Role: message.User, MessageType: typ, ParentMessageID: parent, Parts: parts})
		require.NoError(t, err)
		return m.ID
	}
	source := func(id, start string) message.NoticeSource {
		return message.NoticeSource{ID: id, Start: start, Kind: message.NoticeSourceResult, Text: "- Subagent " + id + " completed:\n  " + id + "-ENTRY"}
	}
	u := add("", message.MessageTypeMessage, message.TextContent{Text: "start them"})
	start := add(u, message.MessageTypeMessage, message.TextContent{Text: "started"})
	onPath := add(start, message.MessageTypeJobEvent, message.TextContent{Text: "x"}, message.NoticeSourcesContent{Sources: []message.NoticeSource{source("X", start)}})
	add(start, message.MessageTypeJobEvent, message.TextContent{Text: "xyw"}, message.NoticeSourcesContent{Sources: []message.NoticeSource{source("X", start), source("Y", start), source("W", start)}})
	leaf := add(onPath, message.MessageTypeMessage, message.TextContent{Text: "go on"})
	return craftedTree{f: f, leaf: leaf}
}

func TestACarryCopiesEverySourceItMissesAcrossNotices(t *testing.T) {
	t.Parallel()
	tree := newCraftedTree(t)
	tree.f.moveTo(t, tree.leaf)

	notice := tree.f.carriedNotice(t, tree.f.carry(t))

	text := notice.Content().Text
	require.Contains(t, text, "Y-ENTRY")
	require.Contains(t, text, "W-ENTRY")
	require.NotContains(t, text, "X-ENTRY", "the path already holds X")
}

func TestANoticeListingOnlySomeOfWhatsMissingIsNotReused(t *testing.T) {
	t.Parallel()
	tree := newCraftedTree(t)
	partial, err := tree.f.env.messages.Create(t.Context(), tree.f.session, message.CreateMessageParams{
		Role: message.User, MessageType: message.MessageTypeJobEvent, ParentMessageID: tree.leaf,
		Parts: []message.ContentPart{message.TextContent{Text: "y"}, message.NoticeSourcesContent{Sources: []message.NoticeSource{{ID: "Y", Kind: message.NoticeSourceResult, Text: "y"}}}},
	})
	require.NoError(t, err)
	tree.f.moveTo(t, tree.leaf)

	leaf := tree.f.carry(t)

	require.NotEqual(t, partial.ID, leaf)
	notice := tree.f.carriedNotice(t, leaf)
	require.Contains(t, notice.Content().Text, "W-ENTRY")
}

// refreshCountingSessions counts session refreshes.
type refreshCountingSessions struct {
	session.Service
	refreshes atomic.Int64
}

func (s *refreshCountingSessions) Refresh(ctx context.Context, id string) error {
	s.refreshes.Add(1)
	return s.Service.Refresh(ctx, id)
}

func TestACarryThatMovesTheLeafPublishesTheSession(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	c, _ := newReloadTestCoordinator(t, f.env)
	c.jobEvents = f.store
	sessions := &refreshCountingSessions{Service: f.env.sessions}
	c.sessions = sessions
	f.moveTo(t, f.beforeA)
	f.finish()
	f.moveTo(t, f.afterA)

	_, err := c.CarryResults(t.Context(), f.session)

	require.NoError(t, err)
	require.Positive(t, sessions.refreshes.Load())
}

// startCountingSessions counts PendingStarts reads, and fails job starts.
type startCountingSessions struct {
	session.Service
	reads atomic.Int64
}

func (s *startCountingSessions) PendingStarts(ctx context.Context, sessionID string) (map[string]string, error) {
	s.reads.Add(1)
	return s.Service.PendingStarts(ctx, sessionID)
}

func (*startCountingSessions) SetBackgroundJobStart(context.Context, string, string, string) error {
	return errors.New("disk full")
}

func startCountingAgent(env fakeEnv, sessions session.Service, model fantasy.LanguageModel, store *jobevents.Store, agentTools ...fantasy.AgentTool) SessionAgent {
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 10000}}
	return NewSessionAgent(SessionAgentOptions{
		LargeModel: m, SmallModel: m, SystemPrompt: "system", IsYolo: true,
		Sessions: sessions, Messages: env.messages, Tools: agentTools, JobEvents: store,
	})
}

func TestAStepWithNothingWaitingReadsNoStarts(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	sessions := &startCountingSessions{Service: env.sessions}

	require.NoError(t, runJobEventsSession(t, startCountingAgent(env, sessions, &scriptedModel{}, store), sess.ID))

	require.Zero(t, sessions.reads.Load())
}

func TestAJobStartThatCannotBeRecordedIsLogged(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	bash := fantasy.NewAgentTool(tools.BashToolName, "Test bash tool.",
		func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.WithResponseMetadata(fantasy.NewTextResponse("running"), tools.BashResponseMetadata{Background: true, ShellID: "001"}), nil
		})
	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })

	a := startCountingAgent(env, &startCountingSessions{Service: env.sessions}, &scriptedModel{toolName: tools.BashToolName, toolSteps: 1}, store, bash)
	require.NoError(t, runJobEventsSession(t, a, sess.ID))

	require.Contains(t, logs.String(), "Failed to record where a background job started")
}

func TestARetryWhoseBackstopFailedRecordsAFailedCarry(t *testing.T) {
	t.Parallel()
	stillFailed, _ := carryRun(t, false, func(call SessionAgentCall) error {
		call.state.backstopFailed = true
		return nil
	})
	require.True(t, stillFailed, "the next turn looks for the notice the retry lost")
}

func TestABackgroundBashJobStartedByADeferredCallStartsAtItsToolResult(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	key, err := db.New(env.conn).CreateBackgroundJob(t.Context(), db.CreateBackgroundJobParams{
		SessionID: sess.ID, Origin: "explicit", Command: "sleep 9", WorkingDir: "/tmp", StartedAt: 1, InstanceID: "inst",
	})
	require.NoError(t, err)
	jobID := jobstore.FormatID(key)
	bash := fantasy.NewAgentTool(tools.BashToolName, "Test bash tool.",
		func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.WithResponseMetadata(fantasy.NewTextResponse("running as "+jobID), tools.BashResponseMetadata{Background: true, ShellID: jobID}), nil
		})
	_, err = env.messages.AppendToLeaf(t.Context(), sess.ID, message.CreateMessageParams{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "run it"}}})
	require.NoError(t, err)
	assistant, err := env.messages.AppendToLeaf(t.Context(), sess.ID, message.CreateMessageParams{Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "tc-1", Name: tools.BashToolName, Input: "{}", Finished: true},
	}})
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	agent := jobEventsAgent(env, env.messages, &scriptedModel{}, store, bash)

	_, err = agent.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID, NonInteractive: true, state: &runState{},
		Injections: []message.InjectionContent{{Source: message.InjectionSourceHarness, Kind: message.InjectionKindRestart, Text: restartContinueText}},
		restarted: &restart.Marker{
			SessionID: sess.ID, LeafMessageID: assistant.ID, AssistantMessageID: assistant.ID,
			DeferredCalls: []restart.DeferredCall{{ToolCallID: "tc-1", ToolName: tools.BashToolName, Input: "{}", HooksRan: true}},
		},
	})
	require.NoError(t, err)

	starts, err := env.sessions.PendingStarts(t.Context(), sess.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{jobID: toolResultMessageID(t, env, sess.ID, "tc-1")}, starts)
}
