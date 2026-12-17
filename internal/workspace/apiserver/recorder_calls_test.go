package apiserver

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/journal"
	"github.com/stretchr/testify/require"
)

func TestAnEndedCallIsNeverRecordedRunningAgain(t *testing.T) {
	t.Parallel()
	r := newRecorder(journal.New(1 << 20))
	running := api.SubagentCallChanged{CallID: "c", SessionID: "child", ParentID: "p", State: "running"}

	require.True(t, r.recordCall(running))
	require.True(t, r.recordCall(api.SubagentCallChanged{CallID: "c", SessionID: "child", ParentID: "p", State: "completed"}))
	require.False(t, r.recordCall(running), "a lease outliving the end mustn't republish it running")

	r.forgetEndedCalls(map[string]bool{})
	require.False(t, r.callEnded("c"), "once its lease is gone it is forgotten")
}
