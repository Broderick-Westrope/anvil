package agent

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"

	"github.com/stretchr/testify/require"
)

// runningChild leases child to a call on c, as a running task call would.
func runningChild(t *testing.T, c *coordinator, child string) *subagentLease {
	t.Helper()
	lease, err := c.leases.acquire(child, "parent", "call", func(error) {})
	require.NoError(t, err)
	t.Cleanup(func() { c.leases.release(lease) })
	return lease
}

func TestQueuedMessagesListTheUsersSteersAndTheChiefsFollowUps(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease := runningChild(t, c, "child")
	require.NoError(t, c.SteerSubagent("child", "also skip windows", false))
	require.NoError(t, lease.followUpAnswer("The chief answered q7", questionDelivery{id: 7}, SteerFromChief))
	require.NoError(t, lease.followUpAnswer("The user answered q8", questionDelivery{id: 8}, SteerFromUserAnswer))

	all := c.SubagentQueuedMessages("child")

	require.Len(t, all, 3)
	require.Equal(t, PendingSteer{ID: all[0].ID, Text: "also skip windows", From: SteerFromUser}, all[0])
	require.NotEmpty(t, all[0].ID)
	require.Equal(t, PendingSteer{ID: all[1].ID, Text: "The chief answered q7", From: SteerFromChief, QuestionID: 7}, all[1])
	require.Equal(t, SteerFromUserAnswer, all[2].From)
	require.NotEqual(t, all[1].ID, all[2].ID)
}

func TestRemovingASteerDropsItBeforeDelivery(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease := runningChild(t, c, "child")
	require.NoError(t, c.SteerSubagent("child", "one", false))
	require.NoError(t, c.SteerSubagent("child", "two", false))
	steers := c.SubagentQueuedMessages("child")

	require.NoError(t, c.RemoveSubagentSteer("child", steers[0].ID))

	require.Equal(t, []string{"two"}, steerTexts(lease.queued()))
	require.ErrorIs(t, c.RemoveSubagentSteer("child", steers[0].ID), ErrSteerDelivered)
}

func TestTakingBackASteerReturnsItsText(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease := runningChild(t, c, "child")
	require.NoError(t, c.SteerSubagent("child", "one", false))
	id := c.SubagentQueuedMessages("child")[0].ID

	text, err := c.TakeBackSubagentSteer("child", id)

	require.NoError(t, err)
	require.Equal(t, "one", text)
	require.Empty(t, steerTexts(lease.queued()))
	_, err = c.TakeBackSubagentSteer("child", id)
	require.ErrorIs(t, err, ErrSteerDelivered)
}

func TestASteerTakenForDeliveryCantBeRemoved(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease := runningChild(t, c, "child")
	require.NoError(t, c.SteerSubagent("child", "one", false))
	id := c.SubagentQueuedMessages("child")[0].ID

	taken := lease.takePending()

	require.ErrorIs(t, c.RemoveSubagentSteer("child", id), ErrSteerDelivered)
	lease.restore(taken)
	require.Equal(t, id, c.SubagentQueuedMessages("child")[0].ID, "a restored steer keeps its ID")
}

func TestTheChiefsFollowUpsCantBeRemoved(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease := runningChild(t, c, "child")
	require.NoError(t, lease.followUp("keep going"))
	id := c.SubagentQueuedMessages("child")[0].ID

	require.ErrorIs(t, c.RemoveSubagentSteer("child", id), ErrSteerReadOnly)
	_, err := c.TakeBackSubagentSteer("child", id)
	require.ErrorIs(t, err, ErrSteerReadOnly)
	require.Len(t, c.SubagentQueuedMessages("child"), 1)
}

func TestSteerMethodsWithNoCallRunning(t *testing.T) {
	t.Parallel()
	c := &coordinator{}

	require.Empty(t, c.SubagentQueuedMessages("child"))
	require.ErrorIs(t, c.RemoveSubagentSteer("child", "s1"), ErrSteerDelivered)
	_, err := c.TakeBackSubagentSteer("child", "s1")
	require.ErrorIs(t, err, ErrSteerDelivered)
}

func TestAnInterruptSteerIsMarkedAsOne(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	runningChild(t, c, "child")
	require.NoError(t, c.SteerSubagent("child", "stop", true))

	require.True(t, c.SubagentQueuedMessages("child")[0].Interrupt)
}

func TestAnAnswerQueuedForARunningLeadSaysWhoSentIt(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		answer func(t *testing.T, f *leadQuestionFixture, id int64)
		want   SteerSource
	}{
		"chief": {
			answer: func(t *testing.T, f *leadQuestionFixture, id int64) {
				resp := f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": strconv.FormatInt(id, 10), "text": "Use main."})
				require.False(t, resp.IsError, resp.Content)
			},
			want: SteerFromChief,
		},
		"user": {
			answer: func(t *testing.T, f *leadQuestionFixture, id int64) {
				_, err := f.c.AnswerLeadQuestion(t.Context(), id, "Use main.")
				require.NoError(t, err)
			},
			want: SteerFromUserAnswer,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			id := f.ask(t, "Which branch?")
			runningChild(t, f.c, f.leadID)

			tc.answer(t, f, id)

			queued := f.c.SubagentQueuedMessages(f.leadID)
			require.Len(t, queued, 1)
			require.Equal(t, tc.want, queued[0].From)
			require.Equal(t, id, queued[0].QuestionID)
		})
	}
}

// updatesFor claims the notices queued for sessionID and returns the
// update notices among them.
func updatesFor(store *jobevents.Store, sessionID string) []jobevents.ChildResult {
	results, _, _ := store.ClaimNotices(sessionID, 5, nil)
	var updates []jobevents.ChildResult
	for _, r := range results {
		if r.Kind == jobevents.ResultUpdate {
			updates = append(updates, r)
		}
	}
	return updates
}

// runningLead resumes f's lead and holds it in its first step until the
// returned release is called.
func runningLead(t *testing.T, f *leadQuestionFixture) (release func()) {
	t.Helper()
	started, release := f.leadModel.hold()
	t.Cleanup(release)
	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	resp := runTaskTool(t, task, f.chief.ID, TaskParams{Prompt: "keep going", Resume: f.handle, Description: "Fix the leak"})
	require.False(t, resp.IsError, resp.Content)
	<-started
	return release
}

func TestTheChiefHearsOfAMessageTheUserSentALead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	release := runningLead(t, f)
	require.NoError(t, f.c.SteerSubagent(f.leadID, "skip the windows path\nand the docs", false))

	release()
	f.eventuallyIdle(t)

	require.Contains(t, f.leadModel.allPrompts(), "skip the windows path")
	updates := updatesFor(f.store, f.chief.ID)
	require.Len(t, updates, 1)
	require.Equal(t, fmt.Sprintf("- You messaged %s: skip the windows path", f.handle), updates[0].Text)
	require.Equal(t, jobevents.WakeNever, updates[0].Wake)
	require.Equal(t, f.leadID, updates[0].Source)
}

func TestOnlyALeadsCallTellsTheChiefOfMessages(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	tests := map[string]struct {
		params subAgentParams
		want   bool
	}{
		"a new lead":           {params: subAgentParams{AgentType: config.AgentLead}, want: true},
		"a resumed lead":       {params: subAgentParams{Resume: &session.Subagent{AgentType: config.AgentLead}}, want: true},
		"a lead's specialist":  {params: subAgentParams{AgentType: "fixer"}},
		"a resumed specialist": {params: subAgentParams{AgentType: config.AgentLead, Resume: &session.Subagent{AgentType: "fixer"}}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, f.c.leadSteersNotice(&taskCall{params: tt.params}, f.leadID) != nil)
		})
	}
}

func TestAMessageTakenBackTellsTheChiefNothing(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	release := runningLead(t, f)
	require.NoError(t, f.c.SteerSubagent(f.leadID, "skip the windows path", false))
	_, err := f.c.TakeBackSubagentSteer(f.leadID, f.c.SubagentQueuedMessages(f.leadID)[0].ID)
	require.NoError(t, err)

	release()
	f.eventuallyIdle(t)

	require.Empty(t, updatesFor(f.store, f.chief.ID))
}

func TestOnlyALeadsMessagesAreToldToItsParent(t *testing.T) {
	t.Parallel()
	c, _, parent, store := newBackgroundCoordinator(t)
	steered := make(chan struct{})
	agent := newMockAgent(testProvider, 1000, func(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		if len(call.Injections) == 0 {
			<-steered
		} else {
			// The steer was persisted, so it counts as delivered.
			call.state.acceptedUserID = "u"
		}
		return agentResultWithText("done"), nil
	})
	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(c.RunningBackgroundTasks(parent.ID)) == 1 }, 5*time.Second, time.Millisecond)
	child := c.RunningBackgroundTasks(parent.ID)[0].ChildSessionID
	require.NoError(t, c.SteerSubagent(child, "hello", false))
	close(steered)

	queuedResult(t, store, parent.ID)
	require.Empty(t, updatesFor(store, parent.ID))
}

func TestOnlyTheUsersDeliveredSteersAreHeard(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease := runningChild(t, c, "child")
	var heard [][]message.InjectionContent
	lease.onSteersDelivered = func(steers []message.InjectionContent) { heard = append(heard, steers) }
	followUp := message.InjectionContent{Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: "keep going"}
	steer := message.InjectionContent{Source: message.InjectionSourceHuman, Kind: message.InjectionKindSteer, Text: "skip windows"}

	lease.recordDelivered(followUp)
	require.Empty(t, heard, "a delivery with no steer of the user's is not heard")
	lease.recordDelivered(followUp, steer)
	require.Equal(t, [][]message.InjectionContent{{steer}}, heard)
}

func TestARestoredSteerThatWasntClaimedKeepsWhoSentIt(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	lease := runningChild(t, c, "child")

	lease.restore([]message.InjectionContent{
		{Source: message.InjectionSourceHuman, Kind: message.InjectionKindSteer, Text: "skip windows"},
		{Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: "keep going"},
	})

	queued := c.SubagentQueuedMessages("child")
	require.Len(t, queued, 2)
	require.Equal(t, SteerFromUser, queued[0].From)
	require.Equal(t, SteerFromChief, queued[1].From)
}

// steerTexts are the texts of steers, in order.
func steerTexts(steers []PendingSteer) []string {
	var texts []string
	for _, s := range steers {
		texts = append(texts, s.Text)
	}
	return texts
}
