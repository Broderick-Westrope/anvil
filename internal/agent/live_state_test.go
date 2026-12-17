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

func TestRunningSubagentsListsLeasedChildren(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	_, err := c.leases.acquire("b", "p", "call-b", nil)
	require.NoError(t, err)
	_, err = c.leases.acquire("a", "p", "call-a", nil)
	require.NoError(t, err)

	require.Equal(t, []string{"a", "b"}, c.RunningSubagents())
}
