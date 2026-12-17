package apiserver_test

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app/branchsummaries"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/stretchr/testify/require"
)

func TestAttachedBranchSummaries(t *testing.T) {
	f := branchfixture.New(t)
	f.Workspace.App().BranchSummaries = branchsummaries.New(f.Context, func() branchsummaries.Coordinator { return f.Coordinator })
	h := serve(t, f)
	w := attachLive(t, h)
	ctx := t.Context()
	sess := chatted(t, h, w)
	path, err := w.GetBranchPath(ctx, sess.LeafMessageID)
	require.NoError(t, err)
	user := path[0]

	require.Equal(t, h.f.Workspace.AgentBranchSummarizers(), w.AgentBranchSummarizers())
	require.NotEmpty(t, w.AgentBranchSummarizers())
	worth, err := w.AgentBranchWorthSummarizing(ctx, sess.LeafMessageID, user.ID)
	require.NoError(t, err)
	wantWorth, err := h.f.Workspace.AgentBranchWorthSummarizing(ctx, sess.LeafMessageID, user.ID)
	require.NoError(t, err)
	require.Equal(t, wantWorth, worth)

	events := stream(t, h.client("watch"), []string{api.SessionScope(sess.ID)}, "")
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.f.Provider.Enqueue(branchfixture.Response{Text: "never", Started: started, Release: release})
	require.NoError(t, w.MoveLeaf(ctx, sess.ID, user.ID))
	runID, err := w.AgentStartBranchSummary(agent.BranchSummaryRequest{
		SessionID: sess.ID, FromLeafID: sess.LeafMessageID, TargetID: user.ID,
		Agent: w.AgentBranchSummarizers()[0], ChildSessionID: "summary-child",
	})
	require.NoError(t, err)
	require.NotEmpty(t, runID)
	<-started
	w.AgentCancelBranchSummary(sess.ID)
	until(t, events, func(ev api.Event) bool {
		if ev.Type != api.EventBranchSummaryChanged {
			return false
		}
		var b api.BranchSummaryChanged
		require.NoError(t, json.Unmarshal(ev.Data, &b))
		return b.RunID == runID && b.State == "cancelled"
	})

	summary, err := h.f.Messages.Create(h.f.Context, sess.ID, message.CreateMessageParams{
		ParentMessageID: user.ID, Role: message.User, MessageType: message.MessageTypeBranchSummary,
		Parts: []message.ContentPart{message.BranchSummaryContent{Summary: "s"}},
	})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, sess.ID, message.CreateMessageParams{
		ParentMessageID: summary.ID, Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "after"}},
	})
	require.NoError(t, err)
	require.ErrorIs(t, w.AgentDiscardBranchSummary(ctx, sess.ID, summary.ID), agent.ErrBranchSummaryInUse)
	unused, err := h.f.Messages.Create(h.f.Context, sess.ID, message.CreateMessageParams{
		ParentMessageID: user.ID, Role: message.User, MessageType: message.MessageTypeBranchSummary,
		Parts: []message.ContentPart{message.BranchSummaryContent{Summary: "unused"}},
	})
	require.NoError(t, err)
	require.NoError(t, w.AgentDiscardBranchSummary(ctx, sess.ID, unused.ID))
	_, err = h.f.Messages.Get(h.f.Context, unused.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
}
