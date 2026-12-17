package apiserver_test

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

func TestAttachedSessionWrites(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()
	sess, err := w.CreateSession(ctx, "first")
	require.NoError(t, err)

	require.NoError(t, w.RenameSession(ctx, sess.ID, "renamed", false))
	got, err := w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, "renamed", got.Title)
	require.False(t, got.TitleIsCustom)

	got.Title = "saved"
	saved, err := w.SaveSession(ctx, got)
	require.NoError(t, err)
	require.Equal(t, "saved", saved.Title)
	require.True(t, saved.TitleIsCustom)

	require.NoError(t, w.SetSessionPin(ctx, sess.ID, true, "keep"))
	got, err = w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.True(t, got.Pinned)
	require.Equal(t, "keep", got.PinNote)

	require.NoError(t, w.DeleteSession(ctx, sess.ID))
	_, err = w.GetSession(ctx, sess.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestAttachedMessageReadsAndWrites(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()
	sess, err := w.CreateSession(ctx, "chat")
	require.NoError(t, err)
	h.f.Provider.Enqueue(branchfixtureText("hi there"))
	require.NoError(t, w.AgentRun(ctx, sess.ID, "hello", agent.QueuedInput{Text: "hello"}))

	users, err := w.ListUserMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Len(t, users, 1)
	require.Equal(t, "hello", users[0].Content().Text)
	byDir, err := w.ListUserMessagesByWorkingDir(ctx, sess.WorkingDir)
	require.NoError(t, err)
	require.Len(t, byDir, 1)

	tree, err := w.GetAllSessionMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Len(t, tree, 2)
	got, err := w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	path, err := w.GetBranchPath(ctx, got.LeafMessageID)
	require.NoError(t, err)
	require.Len(t, path, 2)
	require.Equal(t, users[0].ID, path[0].ID)

	require.NoError(t, w.MoveLeaf(ctx, sess.ID, users[0].ID))
	got, err = w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, users[0].ID, got.LeafMessageID)

	require.NoError(t, w.WriteMetadataEntry(ctx, sess.ID, message.CreateMessageParams{
		Role: message.System, MessageType: message.MessageTypeThinkingLevelChange,
		Parts: []message.ContentPart{message.ThinkingLevelChangeContent{ThinkingLevel: "high"}},
	}))
	got, err = w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	path, err = w.GetBranchPath(ctx, got.LeafMessageID)
	require.NoError(t, err)
	require.Len(t, path, 2)
	require.Equal(t, message.MessageTypeThinkingLevelChange, path[1].MessageType)
	require.Equal(t, message.ThinkingLevelChangeContent{ThinkingLevel: "high"}, path[1].Parts[0])
}

func TestBranchPathCarriesACursor(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	sess := createSession(t, c)
	msg, err := h.f.Messages.Create(h.f.Context, sess.ID, message.CreateMessageParams{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "x"}}})
	require.NoError(t, err)

	var got api.Messages
	_, err = c.Call(t.Context(), "message.branch_path", map[string]any{"session_id": sess.ID, "leaf_id": msg.ID}, &got)
	require.NoError(t, err)

	require.Len(t, got.Messages, 1)
	require.NotEmpty(t, got.Seq)
}

func chatted(t *testing.T, h *harness, w *remote.Workspace) session.Session {
	t.Helper()
	sess, err := w.CreateSession(t.Context(), "chat")
	require.NoError(t, err)
	h.f.Provider.Enqueue(branchfixtureText("hi there"))
	require.NoError(t, w.AgentRun(t.Context(), sess.ID, "hello", agent.QueuedInput{Text: "hello"}))
	require.Eventually(t, func() bool {
		sess, err = w.GetSession(t.Context(), sess.ID)
		return err == nil && sess.Title != "chat"
	}, 5*time.Second, 20*time.Millisecond)
	return sess
}

func TestAttachedSessionAgentCalls(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()
	sess := chatted(t, h, w)

	labels := func() int {
		n := 0
		for _, r := range h.f.Provider.Requests() {
			if strings.Contains(r.Body, "Label this conversation") {
				n++
			}
		}
		return n
	}
	require.NoError(t, w.AgentRegenerateTitle(ctx, sess.ID))
	require.Eventually(t, func() bool { return labels() == 2 }, 5*time.Second, 20*time.Millisecond)

	leaf, err := w.AgentCarryResults(ctx, sess.ID)
	require.NoError(t, err)
	want, err := h.f.Workspace.AgentCarryResults(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, want, leaf)

	h.f.Provider.Enqueue(branchfixtureText("the summary"))
	require.NoError(t, w.AgentSummarize(ctx, sess.ID))
	msgs, err := w.GetAllSessionMessages(ctx, sess.ID)
	require.NoError(t, err)
	compacted := false
	for _, m := range msgs {
		for _, part := range m.Parts {
			if c, ok := part.(message.CompactionContent); ok {
				compacted = strings.HasPrefix(c.Summary, "the summary")
			}
		}
	}
	require.True(t, compacted, "compacting stores the summary")
}
