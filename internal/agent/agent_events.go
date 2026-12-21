package agent

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// SubagentCallChanged reports that a task call's row was created or ended,
// or that its lease was released.
type SubagentCallChanged struct {
	CallID string
	// SessionID is the call's child session; ParentID the session it works
	// for.
	SessionID, ParentID string
	// State is how the call stands: running when created, else how it
	// ended, or "" when its end isn't known.
	State session.SubagentCallState
}

// LeadQuestionChanged reports a change to a lead's question: its state, an
// answer sent or handed back, its delivery to the chief, or a held wake.
type LeadQuestionChanged struct {
	QuestionID      int64
	LeadID, ChiefID string
	State           session.QuestionState
}

// SessionBusyChanged reports that a run started or ended in a session.
type SessionBusyChanged struct {
	SessionID string
	Busy      bool
}

// agentEvents holds the brokers of the events above. They are created on
// first use, so a coordinator built without NewCoordinator still works.
type agentEvents struct {
	once      sync.Once
	calls     *pubsub.Broker[SubagentCallChanged]
	questions *pubsub.Broker[LeadQuestionChanged]
	busy      *pubsub.Broker[SessionBusyChanged]
}

func (e *agentEvents) init() *agentEvents {
	e.once.Do(func() {
		e.calls = pubsub.NewBroker[SubagentCallChanged]()
		e.questions = pubsub.NewBroker[LeadQuestionChanged]()
		e.busy = pubsub.NewBroker[SessionBusyChanged]()
	})
	return e
}

// shutdown closes the brokers and their subscriptions; later publishes
// are dropped.
func (e *agentEvents) shutdown() {
	e.init()
	e.calls.Shutdown()
	e.questions.Shutdown()
	e.busy.Shutdown()
}

// AgentEventTaps holds one tap per agent event stream; a nil field leaves
// that stream untapped.
type AgentEventTaps struct {
	SteersReturned func(pubsub.Event[SubagentSteersReturned])
	Calls          func(pubsub.Event[SubagentCallChanged])
	Questions      func(pubsub.Event[LeadQuestionChanged])
	Busy           func(pubsub.Event[SessionBusyChanged])
}

// TapAgentEvents taps every steers-returned, task call, lead question and
// busy event as it is published; see [pubsub.Broker.Tap].
func (c *coordinator) TapAgentEvents(taps AgentEventTaps) {
	e := c.events.init()
	e.calls.Tap(taps.Calls)
	e.questions.Tap(taps.Questions)
	e.busy.Tap(taps.Busy)
	if taps.Busy != nil {
		c.admission.setBusyObserver(c.publishBusy)
	}
	c.subagentBroker().Tap(taps.SteersReturned)
}

// SubscribeSubagentCalls implements Coordinator.
func (c *coordinator) SubscribeSubagentCalls(ctx context.Context) <-chan pubsub.Event[SubagentCallChanged] {
	return c.events.init().calls.Subscribe(ctx)
}

// SubscribeLeadQuestions implements Coordinator.
func (c *coordinator) SubscribeLeadQuestions(ctx context.Context) <-chan pubsub.Event[LeadQuestionChanged] {
	return c.events.init().questions.Subscribe(ctx)
}

// SubscribeSessionBusy implements Coordinator.
func (c *coordinator) SubscribeSessionBusy(ctx context.Context) <-chan pubsub.Event[SessionBusyChanged] {
	return c.events.init().busy.Subscribe(ctx)
}

func (c *coordinator) publishBusy(sessionID string, busy bool) {
	c.events.init().busy.PublishMustDeliver(context.Background(), pubsub.UpdatedEvent, SessionBusyChanged{SessionID: sessionID, Busy: busy})
}

func (c *coordinator) publishCall(callID, sessionID, parentID string, state session.SubagentCallState) {
	c.events.init().calls.PublishMustDeliver(context.Background(), pubsub.UpdatedEvent, SubagentCallChanged{
		CallID: callID, SessionID: sessionID, ParentID: parentID, State: state,
	})
}

// callReleased publishes the release of tc's lease, when tc has a row. It
// carries the state the call ended in, even if writing it failed.
func (c *coordinator) callReleased(tc *taskCall) {
	if tc.childID == "" {
		return
	}
	c.publishCall(tc.id, tc.childID, tc.params.SessionID, tc.endState)
	if tc.params.AgentType == config.AgentLead && c.onIdle != nil {
		c.onIdle(tc.childID)
	}
}

func (c *coordinator) publishQuestion(q session.LeadQuestion) {
	c.events.init().questions.PublishMustDeliver(context.Background(), pubsub.UpdatedEvent, LeadQuestionChanged{
		QuestionID: q.ID, LeadID: q.LeadSessionID, ChiefID: q.ChiefSessionID, State: q.State,
	})
}

// publishQuestions publishes the questions ids as they now stand.
func (c *coordinator) publishQuestions(ctx context.Context, ids []int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), subagentCostTimeout)
	defer cancel()
	for _, id := range ids {
		q, err := c.sessions.GetQuestion(ctx, id)
		if err != nil {
			slog.Warn("Failed to load a changed lead question", "question", id, "error", err)
			continue
		}
		c.publishQuestion(q)
	}
}
