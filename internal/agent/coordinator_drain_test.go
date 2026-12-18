package agent_test

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

const todosInput = `{"todos":[{"content":"Fix it","status":"in_progress","active_form":"Fixing it"}]}`

func restartSelf() jobstore.Runner {
	return jobstore.Runner{InstanceID: "inst-drain", PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
}

// turnEnds records the end of each turn the coordinator reports.
type turnEnds struct {
	mu   sync.Mutex
	ends map[string]agent.TurnEvent
}

func observeTurnEnds(f *branchfixture.Fixture) *turnEnds {
	e := &turnEnds{ends: map[string]agent.TurnEvent{}}
	f.Coordinator.(agent.TurnObservable).SetTurnObserver(func(ev agent.TurnEvent) {
		if ev.Started {
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.ends[ev.TurnID] = ev
	})
	return e
}

func (e *turnEnds) wait(t *testing.T, turnID string) agent.TurnEvent {
	t.Helper()
	var ev agent.TurnEvent
	require.Eventually(t, func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		var ok bool
		ev, ok = e.ends[turnID]
		return ok
	}, 10*time.Second, 5*time.Millisecond)
	return ev
}

// startDrain drains f in the background, and returns once the drain has
// begun: it has carried the prompt queued on sessionID for the purpose.
func startDrain(t *testing.T, f *branchfixture.Fixture, sessionID string, deadline time.Duration) <-chan error {
	t.Helper()
	submitter := f.Coordinator.(agent.TurnSubmitter)
	_, err := submitter.SubmitInput(f.Context, sessionID, "queued before the drain", agent.QueuedInput{Text: "queued before the drain"})
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- f.Coordinator.Drain(f.Context, deadline, agent.DrainOptions{}) }()
	require.Eventually(t, func() bool { return len(f.Coordinator.QueuedItems(sessionID)) == 0 }, 5*time.Second, time.Millisecond)
	return done
}

func markers(t *testing.T, f *branchfixture.Fixture) []restart.Marker {
	t.Helper()
	got, err := restart.NewStore(f.Queries).Markers(f.Context, restartSelf().InstanceID)
	require.NoError(t, err)
	return got
}

func TestDrainStopsAStreamingTurnAfterItsToolStepAndWritesAMarker(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	started, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{ToolName: "todos", ToolInput: todosInput, Started: started, Release: release})

	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "plan it", agent.QueuedInput{Text: "plan it"})
	require.NoError(t, err)
	<-started
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	close(release)

	end := ends.wait(t, ticket.TurnID)
	require.ErrorIs(t, end.Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	require.Len(t, f.Provider.Requests(), 1, "the turn starts no step after the drain")

	got := markers(t, f)
	require.Len(t, got, 1)
	m := got[0]
	require.Equal(t, restartSelf(), m.Owner)
	require.Equal(t, sessionID, m.SessionID)
	require.Equal(t, ticket.TurnID, m.TurnID)
	require.True(t, m.LastStepFinished)
	require.False(t, m.DueToCompact)
	require.True(t, m.UserTurn)
	require.Empty(t, m.CallID)
	require.NotEmpty(t, m.AssistantMessageID)
	sess, err := f.Sessions.Get(f.Context, sessionID)
	require.NoError(t, err)
	require.Equal(t, sess.LeafMessageID, m.LeafMessageID, "the marker holds the leaf after the tool result")
}

func TestDrainLetsATurnWhoseModelFinishedEndNormally(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	started, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{Text: "all done", Started: started, Release: release})

	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "say done", agent.QueuedInput{Text: "say done"})
	require.NoError(t, err)
	<-started
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	close(release)

	require.NoError(t, ends.wait(t, ticket.TurnID).Err)
	require.NoError(t, <-drained)
	require.Empty(t, markers(t, f))
}

func TestDrainCancelsATurnStillMidStepAtItsDeadline(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	started := make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{Text: "never sent", Started: started, Release: make(chan struct{})})

	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "think hard", agent.QueuedInput{Text: "think hard"})
	require.NoError(t, err)
	<-started
	drained := startDrain(t, f, sessionID, 50*time.Millisecond)

	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	got := markers(t, f)
	require.Len(t, got, 1)
	require.False(t, got[0].LastStepFinished)
	assistant, err := f.Messages.Get(f.Context, got[0].AssistantMessageID)
	require.NoError(t, err)
	require.Equal(t, "Stopped for an Anvil restart", assistant.FinishPart().Message, "not the user's cancel")
}
