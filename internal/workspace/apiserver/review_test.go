package apiserver_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func leadOwningRepo(t *testing.T, h *harness) (string, string, string) {
	t.Helper()
	chiefID, leadID := chiefWithLead(t, h)
	repo := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q", "-b", "feat/r").CombinedOutput()
	require.NoError(t, err, string(out))
	file := filepath.Join(repo, "r.go")
	require.NoError(t, os.WriteFile(file, []byte("package r\n"), 0o644))
	input, err := json.Marshal(map[string]string{"file_path": file})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w1", Name: tools.WriteToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	_, err = h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET finished_at = ? WHERE id = ?", time.Now().Unix(), "msg-1$$call-1")
	require.NoError(t, err)
	c := h.client("gui")
	require.Eventually(t, func() bool {
		var leads []api.Lead
		_, err := c.Call(t.Context(), "lead.list", nil, &leads)
		return err == nil && len(leads) == 1 && len(leads[0].Changes) == 1
	}, 10*time.Second, 50*time.Millisecond)
	return chiefID, leadID, repo
}

func review(repo, branch string, ownerOnly bool) map[string]any {
	return map[string]any{
		"worktree": repo, "branch": branch, "owner_only": ownerOnly,
		"comments": []map[string]any{{"path": "r.go", "line": 1, "body": "name it after the domain"}},
	}
}

func TestReviewGoesToTheLeadThatOwnsTheBranch(t *testing.T) {
	h := startChief(t)
	_, leadID, repo := leadOwningRepo(t, h)
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err := h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), &got)
	require.NoError(t, err)

	require.Equal(t, leadID, got.SessionID)
	require.Equal(t, "chief", got.Delivered, "the lead has stopped, so its chief gets the review about it")
}

func TestReviewWithNoOwner(t *testing.T) {
	h := startChief(t)
	chiefID, _, repo := leadOwningRepo(t, h)
	c := h.client("revu")

	_, err := c.Call(t.Context(), "review.submit", review(repo, "other", true), nil)
	requireReason(t, err, api.ReasonNotOwner)

	h.f.Provider.Enqueue(branchfixtureText("noted"))
	var got api.ReviewResult
	_, err = c.Call(t.Context(), "review.submit", review(repo, "other", false), &got)
	require.NoError(t, err)
	require.Equal(t, chiefID, got.SessionID)
	require.Equal(t, "chief", got.Delivered)
}

func TestAnEditorMaySubmitReviewsButNothingElse(t *testing.T) {
	h := startPeers(t, apiserver.TreatPeersAsEditor)
	c := h.client("revu")

	_, err := c.Call(t.Context(), "review.submit", review(t.TempDir(), "x", true), nil)
	requireReason(t, err, api.ReasonNotOwner)
	_, err = c.Call(t.Context(), "permission.answer", map[string]any{"id": "x", "decision": "deny"}, nil)
	requireReason(t, err, api.ReasonForbidden)
}

func TestReviewRightAfterAStartFindsTheOwner(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	repo := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q", "-b", "feat/r").CombinedOutput()
	require.NoError(t, err, string(out))
	file := filepath.Join(repo, "r.go")
	require.NoError(t, os.WriteFile(file, []byte("package r\n"), 0o644))
	input, err := json.Marshal(map[string]string{"file_path": file})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w1", Name: tools.WriteToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	_, err = h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET finished_at = ? WHERE id = ?", time.Now().Unix(), "msg-1$$call-1")
	require.NoError(t, err)
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err = h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), &got)
	require.NoError(t, err, "the owner is found without waiting for a background read")
	require.Equal(t, leadID, got.SessionID)
}

func TestAReviewNeedsAWorktreeABranchAndComments(t *testing.T) {
	h := startChief(t)
	full := review(t.TempDir(), "feat/r", false)
	tests := map[string]func(map[string]any){
		"no worktree": func(p map[string]any) { p["worktree"] = "" },
		"no branch":   func(p map[string]any) { p["branch"] = "" },
		"no comments": func(p map[string]any) { p["comments"] = []map[string]any{} },
	}
	for name, without := range tests {
		t.Run(name, func(t *testing.T) {
			p := map[string]any{}
			for k, v := range full {
				p[k] = v
			}
			without(p)

			_, err := h.client("revu").Call(t.Context(), "review.submit", p, nil)

			requireReason(t, err, api.ReasonBadRequest)
		})
	}
}
