package agent_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func TestCoordinatorSubmitInputStartsOrQueuesAndReportsEachTurn(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)
	started, release := make(chan struct{}), make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{Text: "first", Started: started, Release: release}, branchfixture.Response{Text: "second"})

	var mu sync.Mutex
	var events []agent.TurnEvent
	var starts []string
	f.Coordinator.(agent.TurnObservable).SetTurnObserver(func(event agent.TurnEvent) {
		mu.Lock()
		defer mu.Unlock()
		if event.Started {
			starts = append(starts, event.TurnID)
			return
		}
		events = append(events, event)
	})
	submitter := f.Coordinator.(agent.TurnSubmitter)

	first, err := submitter.SubmitInput(f.Context, sessionID, "one", agent.QueuedInput{Text: "one"})
	require.NoError(t, err)
	require.False(t, first.Queued)
	require.NotEmpty(t, first.TurnID)
	<-started

	second, err := submitter.SubmitInput(f.Context, sessionID, "two", agent.QueuedInput{Text: "two"})
	require.NoError(t, err)
	require.True(t, second.Queued)
	require.NotEqual(t, first.TurnID, second.TurnID)
	require.Equal(t, []string{"two"}, promptTexts(f.Coordinator.QueuedItems(sessionID)))

	close(release)
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) == 2
	}, 5*time.Second, 10*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []agent.TurnEvent{
		{SessionID: sessionID, TurnID: first.TurnID},
		{SessionID: sessionID, TurnID: second.TurnID},
	}, events)
	require.Equal(t, []string{first.TurnID, second.TurnID}, starts, "each turn reports its start")
}

func TestCoordinatorSubmitInputRefusesAnEmptyPrompt(t *testing.T) {
	f := branchfixture.New(t)
	sessionID := newParent(t, f)
	_, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "", agent.QueuedInput{})
	require.ErrorIs(t, err, agent.ErrEmptyPrompt)
	_, err = f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, "", "hi", agent.QueuedInput{Text: "hi"})
	require.ErrorIs(t, err, agent.ErrSessionMissing)
}

func TestTurnIDsAreQualifiedByTheProcessEpoch(t *testing.T) {
	// Each process in its own subtest, so one's fixture is torn down
	// before the next is built.
	var ids []string
	for _, process := range []string{"before exec", "after exec"} {
		t.Run(process, func(t *testing.T) {
			f := branchfixture.New(t)
			sessionID := newParent(t, f)
			ticket, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "hi", agent.QueuedInput{Text: "hi"})
			require.NoError(t, err)
			require.Regexp(t, `^[0-9a-f]+\.t1$`, ticket.TurnID)
			require.Eventually(t, func() bool { return !f.Coordinator.IsSessionBusy(sessionID) }, 5*time.Second, 5*time.Millisecond)
			ids = append(ids, ticket.TurnID)
		})
	}
	require.Len(t, ids, 2)
	require.NotEqual(t, ids[0], ids[1], "a process after an exec never reuses a turn ID")
}
