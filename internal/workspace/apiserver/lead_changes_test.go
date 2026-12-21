package apiserver_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestALeadsChangesComeFromTheFilesItWrote(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	repo := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q", "-b", "feat/y").CombinedOutput()
	require.NoError(t, err, string(out))
	file := filepath.Join(repo, "new.go")
	require.NoError(t, os.WriteFile(file, []byte("package y\n"), 0o644))
	input, err := json.Marshal(map[string]string{"file_path": file, "content": "package y\n"})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w1", Name: tools.WriteToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w2", Name: tools.WriteToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	require.Equal(t, []string{file}, apiserver.WrittenFiles(t.Context(), h.s, leadID), "a file written twice is read once")
	c := h.client("gui")
	var before []api.Lead
	_, err = c.Call(t.Context(), "lead.list", nil, &before)
	require.NoError(t, err)
	_, err = h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET finished_at = ? WHERE id = ?", time.Now().Unix(), "msg-1$$call-1")
	require.NoError(t, err)
	_, err = c.Call(t.Context(), "lead.mark_viewed", map[string]any{"session_id": leadID}, nil)
	require.NoError(t, err)

	var leads []api.Lead
	require.Eventually(t, func() bool {
		_, err := c.Call(t.Context(), "lead.list", nil, &leads)
		return err == nil && len(leads) == 1 && len(leads[0].Changes) == 1
	}, 10*time.Second, 50*time.Millisecond)
	change := leads[0].Changes[0]
	require.Equal(t, "feat/y", change.Branch)
	require.Equal(t, []api.ChangedFile{{Path: "new.go", Added: 1}}, change.Files)
}

func TestAFailedWriteIsNotALeadsChange(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	input, err := json.Marshal(map[string]string{"file_path": filepath.Join(t.TempDir(), "denied.go")})
	require.NoError(t, err)
	call, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w9", Name: tools.WriteToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Tool, ParentMessageID: call.ID, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "w9", Name: tools.WriteToolName, Content: "permission denied", IsError: true}},
	})
	require.NoError(t, err)

	require.Empty(t, apiserver.WrittenFiles(t.Context(), h.s, leadID))
}

func writeCall(t *testing.T, h *harness, sessionID, id, input string) {
	t.Helper()
	_, err := h.f.Messages.Create(h.f.Context, sessionID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: id, Name: tools.WriteToolName, Input: input, Finished: true}},
	})
	require.NoError(t, err)
}

func TestARelativeWriteIsUnderTheLeadsWorkingDir(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	writeCall(t, h, leadID, "w1", `{"file_path":"rel.go"}`)

	require.Equal(t, []string{filepath.Join("/work", "rel.go")}, apiserver.WrittenFiles(t.Context(), h.s, leadID), "the lead has its chief's working dir")

	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE sessions SET working_dir = '' WHERE id = ?", leadID)
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(h.f.Workspace.WorkingDir(), "rel.go")}, apiserver.WrittenFiles(t.Context(), h.s, leadID),
		"a session without a working dir writes under the workspace's")
}

func TestAWriteWithoutAPathIsNotALeadsChange(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	writeCall(t, h, leadID, "w1", `{"content":"x"}`)
	writeCall(t, h, leadID, "w2", `not json`)

	require.Empty(t, apiserver.WrittenFiles(t.Context(), h.s, leadID))
}

func TestASubagentWhoseTaskCallFailedStillCountsItsWrites(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	call, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "t1", Name: agent.TaskToolName, Input: `{"prompt":"x"}`, Finished: true}},
	})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Tool, ParentMessageID: call.ID, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "t1", Name: agent.TaskToolName, Content: "the subagent failed", IsError: true}},
	})
	require.NoError(t, err)
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, h.f.Workspace.CreateAgentToolSessionID(call.ID, "t1"), leadID, "Child")
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "half.go")
	writeCall(t, h, child.ID, "w1", `{"file_path":"`+file+`"}`)

	require.Equal(t, []string{file}, apiserver.WrittenFiles(t.Context(), h.s, leadID), "it may have written before failing, and a resume writes in the same child")
}

func TestALeadsCommitsAreTheOnesItsShellsTagged(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	repo := t.TempDir()
	git := func(tag string, args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		if tag != "" {
			cmd.Env = append(cmd.Env, "GIT_REFLOG_ACTION="+args[0]+" "+tag)
		}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	git("", "init", "-q", "-b", "master")
	git("", "commit", "-q", "--allow-empty", "-m", "another lead's")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "notes.md"), []byte("a\n"), 0o644))
	git("", "add", "notes.md")
	git(shell.ReflogTag(leadID), "commit", "-q", "-m", "record the finding")
	sha := git("", "rev-parse", "HEAD")
	input, err := json.Marshal(map[string]string{"command": "git commit -q -m 'record the finding'", "working_dir": repo})
	require.NoError(t, err)
	call, err := h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "b1", Name: tools.BashToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Tool, ParentMessageID: call.ID, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "b1", Name: tools.BashToolName, Content: "exit status 1", IsError: true}},
	})
	require.NoError(t, err)
	_, err = h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET finished_at = ? WHERE id = ?", time.Now().Unix(), "msg-1$$call-1")
	require.NoError(t, err)
	c := h.client("gui")

	var leads []api.Lead
	require.Eventually(t, func() bool {
		_, err := c.Call(t.Context(), "lead.list", nil, &leads)
		return err == nil && len(leads) == 1 && len(leads[0].Changes) == 1
	}, 10*time.Second, 50*time.Millisecond)
	change := leads[0].Changes[0]
	require.Len(t, change.Commits, 1, "a failed shell call may still have committed")
	require.Equal(t, sha, change.Commits[0].SHA)
	require.Equal(t, "record the finding", change.Commits[0].Subject)
	require.Equal(t, []api.ChangedFile{{Path: "notes.md", Added: 1}}, change.Files)
}
