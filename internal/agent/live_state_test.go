package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPendingReturnedSteersPeeksAndTakeNudges(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	nudges := c.subagentBroker().Subscribe(t.Context())
	c.returned = []SubagentSteersReturned{{RootSessionID: "root", SessionID: "child", Steers: []string{"use main"}}}

	require.Len(t, c.PendingReturnedSteers(), 1)
	require.Len(t, c.PendingReturnedSteers(), 1, "peeking leaves them")
	require.Len(t, c.TakeReturnedSteers("root"), 1)
	require.Empty(t, c.PendingReturnedSteers())
	require.Equal(t, "root", (<-nudges).Payload.RootSessionID)
	require.Empty(t, c.TakeReturnedSteers("root"))
	select {
	case <-nudges:
		t.Fatal("an empty take nudges nobody")
	default:
	}
}

func TestRunningCallsListsLeasedChildren(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	_, err := c.leases.acquire("b", "p", "call-b", nil)
	require.NoError(t, err)
	_, err = c.leases.acquire("a", "p", "call-a", nil)
	require.NoError(t, err)

	require.Equal(t, []RunningCall{
		{CallID: "call-a", ChildSessionID: "a", ParentSessionID: "p"},
		{CallID: "call-b", ChildSessionID: "b", ParentSessionID: "p"},
	}, c.RunningCalls())
}

func TestAckReturnedSteersTakesOnlyTheNamedOnes(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	c.handBackSteers("root", "a", nil, nil, "")
	c.handBackSteers("root", "b", nil, nil, "")
	pending := c.PendingReturnedSteers()
	require.Len(t, pending, 2)
	require.NotEqual(t, pending[0].ID, pending[1].ID)

	require.Empty(t, c.AckReturnedSteers("root", "someone else", []string{pending[0].ID}), "only the sender takes its steers")
	taken := c.AckReturnedSteers("root", LocalClient, []string{pending[0].ID, "unknown"})

	require.Len(t, taken, 1)
	require.Equal(t, "a", taken[0].SessionID)
	require.Equal(t, []SubagentSteersReturned{pending[1]}, c.PendingReturnedSteers())
}

func TestReleasedSteersGoToTheServingWindow(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	nudges := c.subagentBroker().Subscribe(t.Context())
	c.handBackSteers("root", "child", []string{"use main"}, nil, "gone")
	<-nudges
	require.Empty(t, c.TakeReturnedSteers("root"), "a client's steers wait for it")

	c.ReleaseReturnedSteers("gone")

	require.Equal(t, "root", (<-nudges).Payload.RootSessionID, "the window is told to take them")
	taken := c.TakeReturnedSteers("root")
	require.Len(t, taken, 1)
	require.Equal(t, []string{"use main"}, taken[0].Steers)
}
