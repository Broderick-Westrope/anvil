package apiserver_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

// startChiefReadingChanges is startChief with real git, no gh and the
// given notes roots.
func startChiefReadingChanges(t *testing.T, agents bool, notesRoots ...string) *harness {
	t.Helper()
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	f.Config.Config().Options.NotesRoots = notesRoots
	noGH := func(context.Context, string, ...string) (string, error) { return "", errors.New("no gh in tests") }
	return serveFixture(t, f, func(s *apiserver.Server) {
		apiserver.TreatPeersAs(s, agents)
		apiserver.ReadChangesWith(s, apiserver.RunGit, noGH)
	}, chief.ID)
}

func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

// repoWithFile makes a git repo on branch holding an uncommitted file.
func repoWithFile(t *testing.T, dir, branch, name string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "init", "-q", "-b", branch).CombinedOutput()
	require.NoError(t, err, string(out))
	file := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(file, []byte("x\n"), 0o644))
	return file
}

type fileCall struct {
	id, tool, path     string
	startedAt          int64
	failed, unfinished bool
}

// createFileCall stores c and, unless it's unfinished, its result.
func createFileCall(t *testing.T, h *harness, sessionID string, c fileCall) message.Message {
	t.Helper()
	msg, err := h.f.Messages.Create(h.f.Context, sessionID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{
			ID: c.id, Name: c.tool, Input: `{"file_path":"` + c.path + `"}`, Finished: true, StartedAt: c.startedAt,
		}},
	})
	require.NoError(t, err)
	if c.unfinished {
		return msg
	}
	_, err = h.f.Messages.Create(h.f.Context, sessionID, message.CreateMessageParams{
		Role: message.Tool, ParentMessageID: msg.ID, Parts: []message.ContentPart{message.ToolResult{ToolCallID: c.id, Name: c.tool, Content: "done", IsError: c.failed}},
	})
	require.NoError(t, err)
	return msg
}

func closeLead(t *testing.T, h *harness, leadID string) {
	t.Helper()
	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE leads SET closed_at = ? WHERE session_id = ?", time.Now().UnixMilli(), leadID)
	require.NoError(t, err)
}

func leadArtifacts(t *testing.T, h *harness, client, leadID string) api.LeadArtifacts {
	t.Helper()
	var got api.LeadArtifacts
	_, err := h.client(client).Call(t.Context(), "lead.artifacts", map[string]any{"session_id": leadID}, &got)
	require.NoError(t, err)
	return got
}

func TestAClosedLeadsArtifactsHoldItsChangesAndRecordedChanges(t *testing.T) {
	notes := resolvedTempDir(t)
	h := startChiefReadingChanges(t, false, notes)
	_, leadID := chiefWithLead(t, h)
	code := repoWithFile(t, resolvedTempDir(t), "feat/y", "new.go")
	recorded := repoWithFile(t, notes, "main", "finding.md")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: code, startedAt: 2000})
	createFileCall(t, h, leadID, fileCall{id: "w2", tool: tools.WriteToolName, path: recorded, startedAt: 1000})
	closeLead(t, h, leadID)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Changes, 1)
	require.Equal(t, "feat/y", got.Changes[0].Branch)
	require.Equal(t, []api.ChangedFile{{Path: "new.go", Added: 1}}, got.Changes[0].Files)
	require.Len(t, got.Recorded, 1)
	require.Equal(t, notes, got.Recorded[0].Repo)
	require.Equal(t, []api.ChangedFile{{Path: "finding.md", Added: 1}}, got.Recorded[0].Files)
	require.Equal(t, []api.TouchedFile{
		{Path: code, FirstAt: 2000, LastAt: 2000, Edits: 1},
		{Path: recorded, FirstAt: 1000, LastAt: 1000, Edits: 1},
	}, got.Files)
}

func TestALeadsTouchedFilesSpanItsRunsAndSpecialists(t *testing.T) {
	h := startChiefReadingChanges(t, false)
	_, leadID := chiefWithLead(t, h)
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	createFileCall(t, h, leadID, fileCall{id: "c1", tool: tools.EditToolName, path: path("a.go"), startedAt: 5000})
	createFileCall(t, h, leadID, fileCall{id: "c2", tool: tools.WriteToolName, path: path("a.go"), startedAt: 1000})
	createFileCall(t, h, leadID, fileCall{id: "c3", tool: tools.WriteToolName, path: path("f.go"), startedAt: 2000})
	createFileCall(t, h, leadID, fileCall{id: "c4", tool: tools.WriteToolName, path: path("e.go"), startedAt: 2000})
	unstarted := createFileCall(t, h, leadID, fileCall{id: "c5", tool: tools.MultiEditToolName, path: path("b.go")})
	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE messages SET created_at = 4 WHERE id = ?", unstarted.ID)
	require.NoError(t, err)
	createFileCall(t, h, leadID, fileCall{id: "c6", tool: tools.EditToolName, path: path("c.go"), startedAt: 9000, failed: true})
	createFileCall(t, h, leadID, fileCall{id: "c8", tool: tools.WriteToolName, path: path("g.go"), startedAt: 9500, unfinished: true})
	task, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "t1", Name: agent.TaskToolName, Input: `{"prompt":"x"}`, Finished: true}},
	})
	require.NoError(t, err)
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, h.f.Workspace.CreateAgentToolSessionID(task.ID, "t1"), leadID, "Specialist")
	require.NoError(t, err)
	createFileCall(t, h, child.ID, fileCall{id: "s1", tool: tools.EditToolName, path: path("d.go"), startedAt: 3000})
	createFileCall(t, h, leadID, fileCall{id: "c7", tool: tools.ViewToolName, path: path("read.go"), startedAt: 8000})
	closeLead(t, h, leadID)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.TouchedFile{
		{Path: path("a.go"), FirstAt: 1000, LastAt: 5000, Edits: 2},
		{Path: path("b.go"), FirstAt: 4000, LastAt: 4000, Edits: 1},
		{Path: path("d.go"), FirstAt: 3000, LastAt: 3000, Edits: 1},
		{Path: path("e.go"), FirstAt: 2000, LastAt: 2000, Edits: 1},
		{Path: path("f.go"), FirstAt: 2000, LastAt: 2000, Edits: 1},
	}, got.Files, "newest first, ties by path; a failed edit, one with no result yet and a read don't count")
	require.Empty(t, got.Changes)
}

func TestAgentsMayNotReadALeadsArtifacts(t *testing.T) {
	h := startChiefReadingChanges(t, true)
	_, leadID := chiefWithLead(t, h)

	_, err := h.client("agent").Call(t.Context(), "lead.artifacts", map[string]any{"session_id": leadID}, nil)

	requireReason(t, err, api.ReasonForbidden)
}

func TestAnUnknownLeadsArtifactsAreNotFound(t *testing.T) {
	h := startChief(t)

	_, err := h.client("gui").Call(t.Context(), "lead.artifacts", map[string]any{"session_id": "nobody"}, nil)

	requireReason(t, err, api.ReasonNotFound)
}

func TestALeadsArtifactsKeepTheFilesReadBeforeASpecialistCannotBeRead(t *testing.T) {
	h := startChiefReadingChanges(t, false)
	_, leadID := chiefWithLead(t, h)
	file := filepath.Join(t.TempDir(), "a.go")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 7})
	task, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "t1", Name: agent.TaskToolName, Input: `{"prompt":"x"}`, Finished: true}},
	})
	require.NoError(t, err)
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, h.f.Workspace.CreateAgentToolSessionID(task.ID, "t1"), leadID, "Specialist")
	require.NoError(t, err)
	unreadable := createFileCall(t, h, child.ID, fileCall{id: "s1", tool: tools.EditToolName, path: filepath.Join(t.TempDir(), "b.go"), startedAt: 3})
	_, err = h.f.Conn.ExecContext(h.f.Context, "UPDATE messages SET parts = 'not json' WHERE id = ?", unreadable.ID)
	require.NoError(t, err)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.TouchedFile{{Path: file, FirstAt: 7, LastAt: 7, Edits: 1}}, got.Files)
	require.True(t, got.Partial)
}

// stalledLead holds List of the lead chiefWithLead makes until its ctx ends.
type stalledLead struct{ message.Service }

func (m stalledLead) List(ctx context.Context, sessionID string) ([]message.Message, error) {
	if sessionID == "msg-1$$call-1" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return m.Service.List(ctx, sessionID)
}

func TestALeadsArtifactsArePartialWhenTheDeadlineCutsTheirMessagesShort(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	f.Workspace.App().Messages = stalledLead{Service: f.Messages}
	h := serveFixture(t, f, func(s *apiserver.Server) {
		apiserver.TreatPeersAs(s, false)
		apiserver.ReadChangesWith(s, apiserver.RunGit, ghByArg(nil))
		apiserver.ReadArtifactsWithin(s, time.Second)
	}, chief.ID)
	_, leadID := chiefWithLead(t, h)
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: filepath.Join(t.TempDir(), "a.go"), startedAt: 7})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Empty(t, got.Files, "the deadline passed before the lead's messages were read")
	require.True(t, got.Partial)
}

func TestALeadsArtifactsFailWhenTheDeadlinePassesBeforeTheLeadIsChecked(t *testing.T) {
	h := startChiefWith(t, apiserver.RunGit, ghByArg(nil), time.Nanosecond)
	_, leadID := chiefWithLead(t, h)

	_, err := h.client("gui").Call(t.Context(), "lead.artifacts", map[string]any{"session_id": leadID}, nil)

	require.ErrorContains(t, err, "context deadline exceeded")
}

func TestALeadsArtifactsListWhatASpecialistItResumedWroteInItsOriginalSession(t *testing.T) {
	h := startChiefReadingChanges(t, false)
	chiefID, leadID := chiefWithLead(t, h)
	specialist, err := h.f.Sessions.CreateTaskSession(h.f.Context, "msg-5$$call-5", chiefID, "Specialist")
	require.NoError(t, err)
	resume, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "t2", Name: agent.TaskToolName, Input: `{"prompt":"x"}`, Finished: true}},
	})
	require.NoError(t, err)
	require.NoError(t, h.f.Sessions.CreateSubagentCall(h.f.Context, session.SubagentCall{
		ID: h.f.Workspace.CreateAgentToolSessionID(resume.ID, "t2"), SessionID: specialist.ID, Kind: session.SubagentCallResume,
	}))
	file := filepath.Join(t.TempDir(), "a.go")
	createFileCall(t, h, specialist.ID, fileCall{id: "s1", tool: tools.EditToolName, path: file, startedAt: 3})
	closeLead(t, h, leadID)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.TouchedFile{{Path: file, FirstAt: 3, LastAt: 3, Edits: 1}}, got.Files)
	require.False(t, got.Partial)
}

func TestALeadsArtifactsReadTheChangesOfTheFilesReadBeforeASpecialistCannotBeRead(t *testing.T) {
	h := startChiefReadingChanges(t, false)
	_, leadID := chiefWithLead(t, h)
	file := repoWithFile(t, resolvedTempDir(t), "feat/y", "new.go")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 7})
	task, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "t1", Name: agent.TaskToolName, Input: `{"prompt":"x"}`, Finished: true}},
	})
	require.NoError(t, err)
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, h.f.Workspace.CreateAgentToolSessionID(task.ID, "t1"), leadID, "Specialist")
	require.NoError(t, err)
	unreadable := createFileCall(t, h, child.ID, fileCall{id: "s1", tool: tools.EditToolName, path: filepath.Join(t.TempDir(), "b.go"), startedAt: 3})
	_, err = h.f.Conn.ExecContext(h.f.Context, "UPDATE messages SET parts = 'not json' WHERE id = ?", unreadable.ID)
	require.NoError(t, err)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Changes, 1)
	require.Equal(t, "feat/y", got.Changes[0].Branch)
	require.True(t, got.Partial)
}

// unreadableReports fails every ListSubagentCallResults.
type unreadableReports struct{ session.Service }

func (unreadableReports) ListSubagentCallResults(context.Context, string) ([]string, error) {
	return nil, errors.New("database is locked")
}

func TestALeadsArtifactsReadItsChangesThoughItsReportsCannotBeRead(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	f.Workspace.App().Sessions = unreadableReports{Service: f.Sessions}
	h := serveFixture(t, f, func(s *apiserver.Server) {
		apiserver.TreatPeersAs(s, false)
		apiserver.ReadChangesWith(s, apiserver.RunGit, ghByArg(nil))
	}, chief.ID)
	_, leadID := chiefWithLead(t, h)
	file := repoWithFile(t, resolvedTempDir(t), "feat/y", "new.go")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 7})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Changes, 1)
	require.Empty(t, got.PRs)
	require.True(t, got.Partial)
}

// unreadableTaskCalls fails every GetSubagentCall.
type unreadableTaskCalls struct{ session.Service }

func (unreadableTaskCalls) GetSubagentCall(context.Context, string) (session.SubagentCall, error) {
	return session.SubagentCall{}, errors.New("database is locked")
}

func startChiefFailingTaskCallReads(t *testing.T) *harness {
	t.Helper()
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	f.Workspace.App().Sessions = unreadableTaskCalls{Service: f.Sessions}
	return serveFixture(t, f, func(s *apiserver.Server) {
		apiserver.TreatPeersAs(s, false)
		apiserver.ReadChangesWith(s, apiserver.RunGit, ghByArg(nil))
	}, chief.ID)
}

func TestALeadsArtifactsWalkATaskCallItCannotReadIntoItsDerivedSession(t *testing.T) {
	h := startChiefFailingTaskCallReads(t)
	_, leadID := chiefWithLead(t, h)
	task, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "t1", Name: agent.TaskToolName, Input: `{"prompt":"x"}`, Finished: true}},
	})
	require.NoError(t, err)
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, h.f.Workspace.CreateAgentToolSessionID(task.ID, "t1"), leadID, "Specialist")
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "d.go")
	createFileCall(t, h, child.ID, fileCall{id: "s1", tool: tools.EditToolName, path: file, startedAt: 3})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.TouchedFile{{Path: file, FirstAt: 3, LastAt: 3, Edits: 1}}, got.Files)
	require.True(t, got.Partial, "a resumed specialist's original session may be missing")
}

func TestALeadsArtifactsKeepWalkingPastASpecialistTheyCannotRead(t *testing.T) {
	h := startChiefReadingChanges(t, false)
	_, leadID := chiefWithLead(t, h)
	dir := t.TempDir()
	specialist := func(callID, name string) string {
		task, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
			Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: callID, Name: agent.TaskToolName, Input: `{"prompt":"x"}`, Finished: true}},
		})
		require.NoError(t, err)
		child, err := h.f.Sessions.CreateTaskSession(h.f.Context, h.f.Workspace.CreateAgentToolSessionID(task.ID, callID), leadID, name)
		require.NoError(t, err)
		return child.ID
	}
	unreadable := createFileCall(t, h, specialist("t1", "First"), fileCall{id: "s1", tool: tools.EditToolName, path: filepath.Join(dir, "b.go"), startedAt: 3})
	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE messages SET parts = 'not json' WHERE id = ?", unreadable.ID)
	require.NoError(t, err)
	file := filepath.Join(dir, "e.go")
	createFileCall(t, h, specialist("t2", "Second"), fileCall{id: "s2", tool: tools.EditToolName, path: file, startedAt: 5})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.TouchedFile{{Path: file, FirstAt: 5, LastAt: 5, Edits: 1}}, got.Files)
	require.True(t, got.Partial)
}

func TestALeadsTouchedFileIsOneRowHoweverItsPathIsSpelled(t *testing.T) {
	h := startChiefReadingChanges(t, false)
	_, leadID := chiefWithLead(t, h)
	dir := t.TempDir()
	file := filepath.Join(dir, "c.go")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: dir + "/b/../c.go", startedAt: 3})
	createFileCall(t, h, leadID, fileCall{id: "w2", tool: tools.EditToolName, path: file, startedAt: 5})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.TouchedFile{{Path: file, FirstAt: 3, LastAt: 5, Edits: 2}}, got.Files)
}
