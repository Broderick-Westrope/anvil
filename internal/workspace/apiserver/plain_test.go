package apiserver_test

import (
	"context"
	"database/sql"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/stretchr/testify/require"
)

// attachLive returns a remote workspace that applies h's event stream, so
// its writes return once their effects arrived instead of timing out.
func attachLive(t *testing.T, h *harness) *remote.Workspace {
	t.Helper()
	w := attach(t, h)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go w.Subscribe(tea.NewProgram(nil, tea.WithContext(ctx)))
	return w
}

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
	require.Empty(t, w.NotCarried())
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
	require.Empty(t, w.NotCarried())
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

// startWith is start with fixture options.
func startWith(t *testing.T, opts ...branchfixture.Option) *harness {
	t.Helper()
	f := branchfixture.New(t, opts...)
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	apiserver.TreatPeersAs(s, false)
	l, err := s.Listen(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return &harness{f: f, s: s, socket: l.Endpoint.Socket}
}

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
	require.Empty(t, w.NotCarried())
}
