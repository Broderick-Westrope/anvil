package agent_test

import (
	"os"
	"strings"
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

func TestResumeAfterRestartContinuesTheTurnThenRunsTheCarriedPromptsInOrder(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	var mu sync.Mutex
	var resumes []agent.TurnEvent
	observer := f.Coordinator.(agent.TurnObservable)
	observer.SetTurnObserver(func(ev agent.TurnEvent) {
		if ev.Started && ev.Resumes != "" {
			mu.Lock()
			resumes = append(resumes, ev)
			mu.Unlock()
		}
		if !ev.Started {
			ends.mu.Lock()
			ends.ends[ev.TurnID] = ev
			ends.mu.Unlock()
		}
	})
	started, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "todos", ToolInput: todosInput, Started: started, Release: release},
		branchfixture.Response{Text: "continued"},
		branchfixture.Response{Text: "first reply"},
		branchfixture.Response{Text: "second reply"},
	)
	submitter := f.Coordinator.(agent.TurnSubmitter)
	ticket, err := submitter.SubmitInput(f.Context, sessionID, "plan it", agent.QueuedInput{Text: "plan it"})
	require.NoError(t, err)
	<-started
	drained := startDrain(t, f, sessionID, 2*time.Minute)
	during, err := submitter.SubmitInput(f.Context, sessionID, "sent during the drain", agent.QueuedInput{Text: "sent during the drain"})
	require.NoError(t, err)
	require.True(t, during.Queued, "a prompt sent during the drain queues")
	close(release)
	require.ErrorIs(t, ends.wait(t, ticket.TurnID).Err, agent.ErrRestarting)
	require.NoError(t, <-drained)
	require.Empty(t, f.Coordinator.QueuedItems(sessionID), "the drain carried every queued prompt")

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))

	require.Eventually(t, func() bool { return len(f.Provider.Requests()) == 4 && !f.Coordinator.IsSessionBusy(sessionID) }, 10*time.Second, 5*time.Millisecond)
	requests := f.Provider.Requests()
	require.Contains(t, requests[1].Body, "Anvil restarted for an update; continue where you left off")
	require.Contains(t, requests[2].Body, "queued before the drain")
	require.NotContains(t, requests[2].Body, "sent during the drain")
	require.Contains(t, requests[3].Body, "sent during the drain")
	require.Empty(t, markers(t, f), "a marker is deleted once its resume is admitted")
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, resumes, 1)
	require.Equal(t, ticket.TurnID, resumes[0].Resumes)
	require.Equal(t, sessionID, resumes[0].SessionID)
}

func compactingTurn(t *testing.T, f *branchfixture.Fixture, sessionID string, release chan struct{}) string {
	t.Helper()
	compacting := make(chan struct{})
	f.Provider.Enqueue(
		branchfixture.Response{Text: "a long reply", InputTokens: 190000},
		branchfixture.Response{Text: "the summary", Started: compacting, Release: release},
	)
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "go on", agent.QueuedInput{Text: "go on"})
	require.NoError(t, err)
	<-compacting
	return ticket.TurnID
}

func TestDrainGivesARunningCompactionLongerThanItsDeadline(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	release := make(chan struct{})
	turnID := compactingTurn(t, f, sessionID, release)

	drained := startDrain(t, f, sessionID, 20*time.Millisecond)
	select {
	case <-drained:
		t.Fatal("the drain cut the compaction off at its deadline")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)

	require.NoError(t, ends.wait(t, turnID).Err)
	require.NoError(t, <-drained)
	require.Empty(t, markers(t, f))
}

func TestDrainWithoutTheCompactionExtensionMarksACancelledCompaction(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	ends := observeTurnEnds(f)
	turnID := compactingTurn(t, f, sessionID, make(chan struct{}))

	_, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "queued", agent.QueuedInput{Text: "queued"})
	require.NoError(t, err)
	require.NoError(t, f.Coordinator.Drain(f.Context, 20*time.Millisecond, agent.DrainOptions{NoCompactionExtension: true}))

	require.ErrorIs(t, ends.wait(t, turnID).Err, agent.ErrRestarting)
	got := markers(t, f)
	require.Len(t, got, 1)
	require.True(t, got[0].DueToCompact, "the resume compacts first")
}

func TestAResumeDueToCompactCompactsFirst(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	f.Provider.Enqueue(branchfixture.Response{Text: "earlier reply"})
	_, err := f.Coordinator.Run(f.Context, sessionID, "earlier prompt")
	require.NoError(t, err)
	f.Provider.Enqueue(branchfixture.Response{Text: "the summary"}, branchfixture.Response{Text: "continued"})
	sess, err := f.Sessions.Get(f.Context, sessionID)
	require.NoError(t, err)
	require.NoError(t, restart.NewStore(f.Queries).SaveMarker(f.Context, restart.Marker{
		Owner: restartSelf(), SessionID: sessionID, TurnID: "e0.t1", LeafMessageID: sess.LeafMessageID, LastStepFinished: true, DueToCompact: true,
	}))

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))

	require.Eventually(t, func() bool { return len(f.Provider.Requests()) == 3 && !f.Coordinator.IsSessionBusy(sessionID) }, 10*time.Second, 5*time.Millisecond)
	requests := f.Provider.Requests()
	require.False(t, strings.Contains(requests[1].Body, "Anvil restarted for an update"), "the compaction comes first")
	require.True(t, strings.Contains(requests[2].Body, "Anvil restarted for an update; continue where you left off"))
	require.True(t, strings.Contains(requests[2].Body, "the summary"), "the resumed turn starts from the summary")
}

func TestADrainThatCantWaitCarriesGrantsBeforeWaitingForTurns(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	f.Permissions.AutoApproveSession(sessionID)
	started := make(chan struct{})
	release := make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{Text: "slow", Started: started, Release: release})
	_, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "think hard", agent.QueuedInput{Text: "think hard"})
	require.NoError(t, err)
	<-started
	store := restart.NewStore(f.Queries)
	drained := make(chan error, 1)
	go func() {
		drained <- f.Coordinator.Drain(f.Context, 10*time.Second, agent.DrainOptions{GrantsFirst: true})
	}()

	require.Eventually(t, func() bool {
		grants, err := store.TakeGrants(f.Context, restartSelf().InstanceID, func(string) bool { return true })
		require.NoError(t, err)
		return len(grants) == 1
	}, 5*time.Second, 5*time.Millisecond, "the grants are written while the turn still runs")
	close(release)
	require.NoError(t, <-drained)
	grants, err := store.TakeGrants(f.Context, restartSelf().InstanceID, func(string) bool { return true })
	require.NoError(t, err)
	require.Empty(t, grants, "the drain's end doesn't write them again")
}

func heldTurnFixture(t *testing.T) (f *branchfixture.Fixture, sessionID string, release chan struct{}) {
	t.Helper()
	f = branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID = newParent(t, f)
	started := make(chan struct{})
	release = make(chan struct{})
	f.Provider.Enqueue(
		branchfixture.Response{ToolName: "todos", ToolInput: todosInput, Started: started, Release: release},
		branchfixture.Response{Text: "continued"},
	)
	_, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "plan it", agent.QueuedInput{Text: "plan it"})
	require.NoError(t, err)
	<-started
	return f, sessionID, release
}

func TestASecondDrainTightensTheDeadlineOfTheOneInFlight(t *testing.T) {
	f, _, release := heldTurnFixture(t)
	t.Cleanup(func() { close(release) })
	var mu sync.Mutex
	var starts int
	opts := agent.DrainOptions{AtStart: func() {
		mu.Lock()
		defer mu.Unlock()
		starts++
	}}
	first := make(chan error, 1)
	go func() { first <- f.Coordinator.Drain(f.Context, 2*time.Minute, opts) }()
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return starts == 1 }, 5*time.Second, time.Millisecond)

	second := make(chan error, 1)
	go func() { second <- f.Coordinator.Drain(f.Context, 100*time.Millisecond, opts) }()

	for _, done := range []chan error{first, second} {
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(10 * time.Second):
			t.Fatal("the drain kept the first drain's two minutes")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, starts, "the second drain neither kills jobs again nor carries again")
	got := markers(t, f)
	require.Len(t, got, 1)
	require.False(t, got[0].LastStepFinished, "the tightened deadline cancelled the turn mid-step")
}

func TestASecondDrainAskingForGrantsFirstCarriesThemAtOnceAndOnce(t *testing.T) {
	f, sessionID, release := heldTurnFixture(t)
	f.Permissions.AutoApproveSession(sessionID)
	first := make(chan error, 1)
	go func() { first <- f.Coordinator.Drain(f.Context, 2*time.Minute, agent.DrainOptions{}) }()
	store := restart.NewStore(f.Queries)

	second := make(chan error, 1)
	go func() {
		second <- f.Coordinator.Drain(f.Context, 2*time.Minute, agent.DrainOptions{GrantsFirst: true})
	}()

	var grants []restart.Grants
	require.Eventually(t, func() bool {
		got, err := store.TakeGrants(f.Context, restartSelf().InstanceID, func(string) bool { return true })
		require.NoError(t, err)
		grants = append(grants, got...)
		return len(grants) > 0
	}, 5*time.Second, 10*time.Millisecond, "grants are written before the turn ends, in case the signal's kill comes first")
	close(release)
	require.NoError(t, <-first)
	require.NoError(t, <-second)
	again, err := store.TakeGrants(f.Context, restartSelf().InstanceID, func(string) bool { return true })
	require.NoError(t, err)
	require.Empty(t, again, "the first drain doesn't carry them a second time")
}

func TestADrainAfterAResumeDrainsAgain(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	var starts int
	opts := agent.DrainOptions{AtStart: func() { starts++ }}
	require.NoError(t, f.Coordinator.Drain(f.Context, time.Second, opts))
	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))

	require.NoError(t, f.Coordinator.Drain(f.Context, time.Second, opts))

	require.Equal(t, 2, starts)
}

func TestATurnWhoseResumeMarkerCantBeSavedResumesInPlace(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(restartSelf()))
	sessionID := newParent(t, f)
	_, err := f.Conn.ExecContext(f.Context, "DROP TABLE resume_markers")
	require.NoError(t, err)
	ends := observeTurnEnds(f)
	started, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{ToolName: "todos", ToolInput: todosInput, Started: started, Release: release})
	ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "plan it", agent.QueuedInput{Text: "plan it"})
	require.NoError(t, err)
	<-started

	drained := startDrain(t, f, sessionID, 2*time.Minute)
	close(release)

	end := ends.wait(t, ticket.TurnID)
	require.ErrorIs(t, end.Err, agent.ErrRestarting, "the turn stops for the restart rather than failing")
	require.ErrorContains(t, <-drained, "couldn't save the resume markers of 1 stopped turns")
	f.Provider.Enqueue(branchfixture.Response{Text: "planned"}, branchfixture.Response{Text: "queued done"})
	require.Error(t, f.Coordinator.ResumeAfterRestart(f.Context), "the table still can't be read")
	require.Eventually(t, func() bool {
		return len(f.Provider.Requests()) >= 3 && !f.Coordinator.IsSessionBusy(sessionID)
	}, 10*time.Second, 5*time.Millisecond)
	require.Contains(t, f.Provider.Requests()[1].Body, "Anvil restarted for an update")

	require.NoError(t, f.Coordinator.Drain(f.Context, time.Second, agent.DrainOptions{}), "the resumed turn spent its held marker")
}

func TestAPausedQueuedPromptComesBackPausedAfterARestart(t *testing.T) {
	f, sessionID, release := heldTurnFixture(t)
	submitter := f.Coordinator.(agent.TurnSubmitter)
	_, err := submitter.SubmitInput(f.Context, sessionID, "held prompt", agent.QueuedInput{Text: "held prompt"})
	require.NoError(t, err)
	f.Coordinator.SetQueuePaused(sessionID, true)
	close(release)
	require.Eventually(t, func() bool { return !f.Coordinator.IsSessionBusy(sessionID) }, 10*time.Second, 5*time.Millisecond)
	require.NoError(t, f.Coordinator.Drain(f.Context, time.Minute, agent.DrainOptions{}))
	require.Empty(t, f.Coordinator.QueuedItems(sessionID))

	require.NoError(t, f.Coordinator.ResumeAfterRestart(f.Context))

	queued := f.Coordinator.QueuedItems(sessionID)
	require.Len(t, queued, 1)
	require.Equal(t, "held prompt", queued[0].Input.Text)
	require.True(t, f.Coordinator.QueuePaused(sessionID))
	require.Never(t, func() bool { return len(f.Provider.Requests()) > 2 }, 200*time.Millisecond, 10*time.Millisecond, "the held prompt doesn't run")
}
