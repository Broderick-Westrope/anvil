package apiserver_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app/branchsummaries"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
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

// serve is start for a fixture the test set up itself.
func serve(t *testing.T, f *branchfixture.Fixture) *harness {
	t.Helper()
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

// runningChild starts a task call in a new session whose child blocks
// until the test ends, and returns the child's session ID.
func runningChild(t *testing.T, h *harness, w *remote.Workspace) string {
	t.Helper()
	parent, err := w.CreateSession(t.Context(), "parent")
	require.NoError(t, err)
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.f.Provider.Enqueue(
		branchfixture.Response{ToolName: "task", ToolInput: `{"subagent_type":"reviewer","prompt":"go","description":"go"}`},
		branchfixture.Response{Text: "child", Started: started, Release: release},
		branchfixtureText("parent done"),
	)
	go func() {
		_ = w.AgentRun(context.Background(), parent.ID, "delegate", agent.QueuedInput{Text: "delegate"})
	}()
	<-started
	var child string
	require.NoError(t, h.f.Conn.QueryRowContext(t.Context(), "SELECT id FROM sessions WHERE parent_session_id = ?", parent.ID).Scan(&child))
	return child
}

func TestAttachedSubagentSteersAndCancel(t *testing.T) {
	h := serve(t, branchfixture.New(t, branchfixture.WithAgents("reviewer")))
	w := attachLive(t, h)
	child := runningChild(t, h, w)

	require.NoError(t, w.AgentSteerSubagent(child, "look at main", false))
	pending := h.f.Workspace.AgentSubagentQueuedMessages(child)
	require.Len(t, pending, 1)
	text, err := w.AgentTakeBackSubagentSteer(child, pending[0].ID)
	require.NoError(t, err)
	require.Equal(t, "look at main", text)
	_, err = w.AgentTakeBackSubagentSteer(child, pending[0].ID)
	require.ErrorIs(t, err, agent.ErrSteerDelivered)

	require.NoError(t, w.AgentSteerSubagent(child, "drop me", false))
	pending = h.f.Workspace.AgentSubagentQueuedMessages(child)
	require.Len(t, pending, 1)
	require.NoError(t, w.AgentRemoveSubagentSteer(child, pending[0].ID))
	require.Empty(t, h.f.Workspace.AgentSubagentQueuedMessages(child))

	call, err := w.GetSubagentCall(t.Context(), child)
	require.NoError(t, err)
	require.Equal(t, child, call.SessionID)
	require.Equal(t, session.SubagentCallNew, call.Kind)
	want, err := h.f.Workspace.GetSubagentCall(t.Context(), child)
	require.NoError(t, err)
	require.Equal(t, want, call)
	_, err = w.GetSubagentCall(t.Context(), "no-such-call")
	require.ErrorIs(t, err, sql.ErrNoRows)

	require.True(t, w.AgentCancelSubagent(child))
	require.False(t, w.AgentCancelSubagent("no-such-child"))
	require.Empty(t, w.NotCarried())
}

// chatted returns a session with one finished, titled turn.
func chatted(t *testing.T, h *harness, w *remote.Workspace) session.Session {
	t.Helper()
	sess, err := w.CreateSession(t.Context(), "chat")
	require.NoError(t, err)
	h.f.Provider.Enqueue(branchfixtureText("hi there"))
	require.NoError(t, w.AgentRun(t.Context(), sess.ID, "hello", agent.QueuedInput{Text: "hello"}))
	// Wait out the first turn's title, so it takes no later response.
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

	// The first turn labels the session too, so regenerating makes two.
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
	require.Empty(t, w.NotCarried())
}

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
		require.NoError(t, jsonUnmarshal(ev.Data, &b))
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
	require.Empty(t, w.NotCarried())
}

func TestAttachedFileTracker(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()
	sess, err := w.CreateSession(ctx, "files")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "a.go")

	require.True(t, w.FileTrackerLastReadTime(ctx, sess.ID, path).IsZero())
	w.FileTrackerRecordRead(ctx, sess.ID, path)

	got := w.FileTrackerLastReadTime(ctx, sess.ID, path)
	want := h.f.Workspace.FileTrackerLastReadTime(ctx, sess.ID, path)
	require.False(t, got.IsZero())
	require.Equal(t, want.UnixMilli(), got.UnixMilli())
	files, err := w.FileTrackerListReadFiles(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, []string{path}, files)
	require.Empty(t, w.NotCarried())
}

func TestAttachedHostReads(t *testing.T) {
	h := start(t, false)
	w := attachLive(t, h)
	ctx := t.Context()

	since := time.Now().Add(-time.Hour)
	count, err := w.PermissionUnresolvedCount(ctx, since)
	require.NoError(t, err)
	wantCount, err := h.f.Workspace.PermissionUnresolvedCount(ctx, since)
	require.NoError(t, err)
	require.Equal(t, wantCount, count)
	prompt, err := w.InitializePrompt()
	require.NoError(t, err)
	wantPrompt, err := h.f.Workspace.InitializePrompt()
	require.NoError(t, err)
	require.Equal(t, wantPrompt, prompt)
	require.NotEmpty(t, prompt)

	w.LSPStart(ctx, filepath.Join(h.f.Workspace.WorkingDir(), "main.go"))
	w.LSPStopAll(ctx)
	require.Empty(t, w.NotCarried())
}

func TestPlainWritesAreRefusedToAgents(t *testing.T) {
	h := start(t, true)
	c := h.client("agent")
	human := []string{
		"session.rename", "session.pin", "session.delete", "session.move_leaf", "message.write_metadata",
		"subagent.steer", "subagent.cancel", "subagent.steer_remove", "subagent.steer_take_back",
		"session.regenerate_title", "session.compact", "session.carry_results",
		"branch_summary.start", "branch_summary.cancel", "branch_summary.discard",
		"filetracker.record_read", "lsp.start",
		"mcp.refresh", "mcp.docker_set", "mcp.set_enabled", "mcp.authenticate",
	}
	for _, method := range human {
		t.Run(method, func(t *testing.T) {
			_, err := c.Call(t.Context(), method, map[string]any{}, nil)

			requireReason(t, err, api.ReasonForbidden)
		})
	}
}

func TestPlainReadsAreOpenToAgents(t *testing.T) {
	h := start(t, true)
	c := h.client("agent")
	reads := map[string]map[string]any{
		"message.list_user":           {"session_id": "none"},
		"message.branch_path":         {"leaf_id": "none"},
		"message.tree":                {"session_id": "none"},
		"branch_summary.agents":       {},
		"branch_summary.worth":        {"from_leaf_id": "none"},
		"permission.unresolved_count": {},
		"filetracker.last_read":       {"session_id": "none", "path": "/x"},
		"filetracker.list":            {"session_id": "none"},
		"project.init_prompt":         {},
		"mcp.routes":                  {},
	}
	for method, params := range reads {
		t.Run(method, func(t *testing.T) {
			_, err := c.Call(t.Context(), method, params, nil)

			require.NoError(t, err)
		})
	}
}
