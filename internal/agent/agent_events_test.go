package agent

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// nextEvent waits for the next event on ch.
func nextEvent[T any](t *testing.T, ch <-chan pubsub.Event[T]) pubsub.Event[T] {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	panic("unreachable")
}

func TestARunPublishesItsSessionBusyThenIdle(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), asChief)
	events := c.SubscribeSessionBusy(t.Context())

	_, err := c.admission.submit(t.Context(), "s1", submission{run: func(context.Context) (*fantasy.AgentResult, error) {
		return nil, nil
	}})
	require.NoError(t, err)

	first := nextEvent(t, events)
	require.True(t, first.MustDeliver)
	require.Equal(t, SessionBusyChanged{SessionID: "s1", Busy: true}, first.Payload)
	require.Equal(t, SessionBusyChanged{SessionID: "s1", Busy: false}, nextEvent(t, events).Payload)
}

func TestOnlyAChiefPublishesBusyChanges(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t))

	require.Nil(t, c.admission.onBusy, "nothing outside a chief window listens")
}

func TestTheEventBrokersShutDownWithTheCoordinator(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	c, _ := newReloadTestCoordinatorUntil(t, ctx, testEnv(t), asChief)
	calls := c.SubscribeSubagentCalls(t.Context())
	questions := c.SubscribeLeadQuestions(t.Context())
	busy := c.SubscribeSessionBusy(t.Context())

	cancel()

	require.Eventually(t, func() bool {
		return closed(calls) && closed(questions) && closed(busy)
	}, 5*time.Second, time.Millisecond)
}

// closed reports whether ch is closed, without waiting on it.
func closed[T any](ch <-chan T) bool {
	select {
	case _, ok := <-ch:
		return !ok
	default:
		return false
	}
}

func TestBusyChangesAreReportedOutsideTheAdmissionLock(t *testing.T) {
	t.Parallel()
	a := newAdmission(t.Context())
	var got []SessionBusyChanged
	a.onBusy = func(id string, busy bool) {
		// Would deadlock if called under a.mu.
		_ = a.busy(id)
		got = append(got, SessionBusyChanged{SessionID: id, Busy: busy})
	}

	_, err := a.submit(t.Context(), "s1", submission{run: func(context.Context) (*fantasy.AgentResult, error) {
		return nil, nil
	}})
	require.NoError(t, err)

	require.Equal(t, []SessionBusyChanged{{SessionID: "s1", Busy: true}, {SessionID: "s1", Busy: false}}, got)
}

// callEvents collects n call events from ch.
func callEvents(t *testing.T, ch <-chan pubsub.Event[SubagentCallChanged], n int) []SubagentCallChanged {
	t.Helper()
	var got []SubagentCallChanged
	for range n {
		e := nextEvent(t, ch)
		require.True(t, e.MustDeliver)
		got = append(got, e.Payload)
	}
	return got
}

func TestAForegroundCallPublishesItsStartEndAndRelease(t *testing.T) {
	t.Parallel()
	c, env, parent := newSubagentCallCoordinator(t)
	events := c.SubscribeSubagentCalls(t.Context())
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("done"), nil
	})

	_, err := c.runSubAgent(t.Context(), fixerParams(parent.ID, "call-1", agent))
	require.NoError(t, err)

	link, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	want := SubagentCallChanged{CallID: "msg-1$$call-1", SessionID: link.SessionID, ParentID: parent.ID}
	running, done := want, want
	running.State, done.State = session.SubagentCallRunning, session.SubagentCallCompleted
	require.Equal(t, []SubagentCallChanged{running, done, done}, callEvents(t, events, 3))
}

func TestABackgroundCallPublishesHowItEnded(t *testing.T) {
	t.Parallel()
	c, env, parent, _ := newBackgroundCoordinator(t)
	events := c.SubscribeSubagentCalls(t.Context())
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, &fantasy.ProviderError{StatusCode: 400, Title: "bad request"}
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)

	got := callEvents(t, events, 3)
	link, err := env.sessions.GetSubagentCall(t.Context(), "msg-1$$call-1")
	require.NoError(t, err)
	want := SubagentCallChanged{CallID: "msg-1$$call-1", SessionID: link.SessionID, ParentID: parent.ID}
	running, failed := want, want
	running.State, failed.State = session.SubagentCallRunning, session.SubagentCallFailed
	require.Equal(t, []SubagentCallChanged{running, failed, failed}, got)
}

func TestACallWhoseEndWriteFailsStillPublishesItsRelease(t *testing.T) {
	t.Parallel()
	c, _, parent, _ := newBackgroundCoordinator(t)
	c.sessions = &flakyEnds{Service: c.sessions, fails: endRowAttempts}
	events := c.SubscribeSubagentCalls(t.Context())
	agent := newMockAgent(testProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("kept"), nil
	})

	_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
	require.NoError(t, err)

	got := callEvents(t, events, 2)
	require.Equal(t, session.SubagentCallRunning, got[0].State)
	require.Equal(t, session.SubagentCallCompleted, got[1].State, "the release says how it ended")

	c.AdoptBackgroundCalls(t.Context())
	require.Equal(t, session.SubagentCallCompleted, nextEvent(t, events).Payload.State, "adoption's write publishes too")
}

func TestAdoptionPublishesAnOrphanedCallInterrupted(t *testing.T) {
	t.Parallel()
	c, env, parent, _ := newBackgroundCoordinator(t)
	child, err := env.sessions.CreateTaskSession(t.Context(), "orphan", parent.ID, "Orphan")
	require.NoError(t, err)
	_, err = env.sessions.CreateSubagent(t.Context(), session.Subagent{
		SessionID: child.ID, ParentSessionID: parent.ID, Origin: session.SubagentOriginTask, AgentType: "fixer", Depth: 2,
	})
	require.NoError(t, err)
	require.NoError(t, env.sessions.CreateSubagentCall(t.Context(), session.SubagentCall{
		ID: "msg-1$$call-1", SessionID: child.ID, Kind: session.SubagentCallNew,
		Background: true, State: session.SubagentCallRunning, InstanceID: testInstanceID, Pid: 1,
	}))
	events := c.SubscribeSubagentCalls(t.Context())

	c.AdoptBackgroundCalls(t.Context())

	require.Equal(t, SubagentCallChanged{
		CallID: "msg-1$$call-1", SessionID: child.ID, ParentID: parent.ID, State: session.SubagentCallInterrupted,
	}, nextEvent(t, events).Payload)
}

// questionEventsUntil collects question events from ch until one for id
// is in state want.
func questionEventsUntil(t *testing.T, ch <-chan pubsub.Event[LeadQuestionChanged], id int64, want session.QuestionState) []LeadQuestionChanged {
	t.Helper()
	var got []LeadQuestionChanged
	for {
		e := nextEvent(t, ch)
		require.True(t, e.MustDeliver)
		got = append(got, e.Payload)
		if e.Payload.QuestionID == id && e.Payload.State == want {
			return got
		}
	}
}

func TestQuestionChangesArePublished(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	events := f.c.SubscribeLeadQuestions(t.Context())

	id := f.ask(t, "Which branch?")
	require.Equal(t, LeadQuestionChanged{QuestionID: id, LeadID: f.leadID, ChiefID: f.chief.ID, State: session.QuestionOpen},
		nextEvent(t, events).Payload)

	resp := f.chiefTool(t, QuestionProposeToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "main"})
	require.False(t, resp.IsError, resp.Content)
	require.Equal(t, session.QuestionProposed, nextEvent(t, events).Payload.State)

	resp = f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "Use main."})
	require.False(t, resp.IsError, resp.Content)
	require.Equal(t, session.QuestionProposed, nextEvent(t, events).Payload.State, "the answer was sent")
	questionEventsUntil(t, events, id, session.QuestionAnswered)
}

func TestAQuestionThatCantBeLoadedDoesntStopTheOthersPublishing(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	events := f.c.SubscribeLeadQuestions(t.Context())

	f.c.publishQuestions(t.Context(), []int64{id + 1000, id})

	require.Equal(t, id, nextEvent(t, events).Payload.QuestionID)
}

func TestAnAnswerHandedBackIsPublished(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "other-call", func(error) {})
	require.NoError(t, err)
	resp := f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "Use main."})
	require.False(t, resp.IsError, resp.Content)
	events := f.c.SubscribeLeadQuestions(t.Context())

	f.c.finaliseLease(t.Context(), &taskCall{lease: lease}, nil)
	f.c.leases.release(lease)

	require.Equal(t, LeadQuestionChanged{QuestionID: id, LeadID: f.leadID, ChiefID: f.chief.ID, State: session.QuestionOpen},
		nextEvent(t, events).Payload)
}

func TestDismissingAQuestionIsPublished(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	events := f.c.SubscribeLeadQuestions(t.Context())

	resp := f.chiefTool(t, QuestionDismissToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "reason": "moot"})
	require.False(t, resp.IsError, resp.Content)

	questionEventsUntil(t, events, id, session.QuestionDismissed)
}

// questionsHeard records the question IDs a session agent reports changed.
type questionsHeard struct {
	mu  sync.Mutex
	ids []int64
}

func (h *questionsHeard) hear(_ context.Context, ids []int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ids = append(h.ids, ids...)
}

func (h *questionsHeard) heard() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ids)
}

func TestTheChiefReportsQuestionsItWasDelivered(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	heard := &questionsHeard{}
	chief := chiefWakeAgent(f.env, &dispatchModel{}, f.store)
	chief.onQuestionsChanged = heard.hear

	require.NoError(t, wake(t, chief, f.chief.ID))

	require.Equal(t, []int64{id}, heard.heard())
}

func TestARefusedWakeReportsTheQuestionsItHeld(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	heard := &questionsHeard{}
	chief := chiefWakeAgent(f.env, &dispatchModel{}, f.store)
	chief.onQuestionsChanged = heard.hear
	chief.admission.mu.Lock()
	chief.admission.userQueue(f.chief.ID).paused = true
	chief.admission.mu.Unlock()

	require.ErrorIs(t, wake(t, chief, f.chief.ID), ErrWakeNotAllowed)

	require.Equal(t, []int64{id}, heard.heard())
}

func TestTheCoordinatorsAgentsReportQuestionChanges(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	lead, err := f.c.buildAgent(t.Context(), config.AgentLead, f.c.agentConfigs[config.AgentLead], chiefDepth-1, false)
	require.NoError(t, err)

	require.NotNil(t, lead.(*sessionAgent).onQuestionsChanged)
}

func TestTappingBusyMakesAnyWindowPublishBusyChanges(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t))
	var mu sync.Mutex
	var got []SessionBusyChanged
	c.TapAgentEvents(AgentEventTaps{Busy: func(e pubsub.Event[SessionBusyChanged]) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, e.Payload)
	}})

	_, err := c.admission.submit(t.Context(), "s1", submission{run: func(context.Context) (*fantasy.AgentResult, error) {
		return nil, nil
	}})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Equal([]SessionBusyChanged{{SessionID: "s1", Busy: true}, {SessionID: "s1", Busy: false}}, got)
	}, 5*time.Second, time.Millisecond)
}

func TestTappingWithoutBusyLeavesBusyUnpublished(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t))

	c.TapAgentEvents(AgentEventTaps{})

	require.Nil(t, c.admission.onBusy)
}
