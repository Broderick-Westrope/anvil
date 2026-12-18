package apiserver_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestAttachedQueueEditAndDialogHolds(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()
	sess, err := w.CreateSession(ctx, "queue")
	require.NoError(t, err)
	started := make(chan struct{})
	release := make(chan struct{})
	h.f.Provider.Enqueue(branchfixture.Response{Text: "first", Started: started, Release: release}, branchfixtureText("second"))
	go func() { _ = w.AgentRun(ctx, sess.ID, "one", agent.QueuedInput{Text: "one"}) }()
	<-started
	require.NoError(t, w.AgentRun(ctx, sess.ID, "two", agent.QueuedInput{Text: "two"}))
	items := h.f.Workspace.AgentQueuedItems(sess.ID)
	require.Len(t, items, 1)

	w.AgentSetQueueDialogOpen(sess.ID, true)
	require.Equal(t, 1, apiserver.HoldCount(h.s))
	w.AgentSetQueueDialogOpen(sess.ID, false)
	require.Equal(t, 0, apiserver.HoldCount(h.s))

	in, err := w.AgentEditQueued(sess.ID, items[0].ID)
	require.NoError(t, err)
	require.Equal(t, "two", in.Text)
	require.Equal(t, 1, apiserver.HoldCount(h.s))
	w.AgentEndQueueEdit(sess.ID)
	require.Equal(t, 0, apiserver.HoldCount(h.s))
	close(release)
}
