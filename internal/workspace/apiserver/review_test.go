package apiserver_test

import (
	"context"
	"encoding/json"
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
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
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

// twoLeadsAndRepo starts two leads of one chief that finished at the same
// time and a repo on feat/r, returning the leads in list order and a func
// that records a lead writing a file in the repo.
func twoLeadsAndRepo(t *testing.T, h *harness) ([]api.Lead, string, func(lead string)) {
	t.Helper()
	chiefID, _ := chiefWithLead(t, h)
	second, err := h.f.Sessions.CreateTaskSession(h.f.Context, "msg-2$$call-2", chiefID, "Fix it again")
	require.NoError(t, err)
	_, err = h.f.Sessions.CreateLeadSubagent(h.f.Context, session.Subagent{
		SessionID: second.ID, ParentSessionID: chiefID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chiefID}, session.SubagentCall{ID: second.ID + "-start", SessionID: second.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	require.NoError(t, h.f.Sessions.CreateSubagentCall(h.f.Context, session.SubagentCall{
		ID: "msg-2$$call-2", SessionID: second.ID, Kind: session.SubagentCallNew, Background: true, State: session.SubagentCallCompleted,
	}))
	finished := time.Now().Add(-time.Minute).Unix()
	_, err = h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET finished_at = ?", finished)
	require.NoError(t, err)
	repo := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q", "-b", "feat/r").CombinedOutput()
	require.NoError(t, err, string(out))
	file := filepath.Join(repo, "r.go")
	require.NoError(t, os.WriteFile(file, []byte("package r\n"), 0o644))
	input, err := json.Marshal(map[string]string{"file_path": file})
	require.NoError(t, err)
	var leads []api.Lead
	_, err = h.client("gui").Call(t.Context(), "lead.list", nil, &leads)
	require.NoError(t, err)
	require.Len(t, leads, 2)
	require.Equal(t, leads[0].StateSince, leads[1].StateSince)
	write := func(lead string) {
		_, err := h.f.Messages.Create(h.f.Context, lead, message.CreateMessageParams{
			Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w1", Name: tools.WriteToolName, Input: string(input), Finished: true}},
		})
		require.NoError(t, err)
	}
	return leads, repo, write
}

func TestReviewOfABranchTwoLeadsChangedGoesToTheLaterListed(t *testing.T) {
	h := startChief(t)
	leads, repo, write := twoLeadsAndRepo(t, h)
	write(leads[0].SessionID)
	write(leads[1].SessionID)
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err := h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), &got)
	require.NoError(t, err)

	require.Equal(t, leads[1].SessionID, got.SessionID, "of leads that changed the branch equally recently, the later listed owns it")
}

func TestReviewGoesToTheLeadThatChangedTheBranchNotAnyLaterOne(t *testing.T) {
	h := startChief(t)
	leads, repo, write := twoLeadsAndRepo(t, h)
	write(leads[0].SessionID)
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err := h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), &got)
	require.NoError(t, err)

	require.Equal(t, leads[0].SessionID, got.SessionID, "a lead that wrote nothing in the worktree doesn't own it")
}

func TestAReviewOfAWorktreeGitCantReadIsAnErrorNotNoOwner(t *testing.T) {
	h := startChief(t)
	chiefWithLead(t, h)

	_, err := h.client("revu").Call(t.Context(), "review.submit", map[string]any{
		"worktree": t.TempDir(), "branch": "feat/x", "owner_only": true,
		"comments": []map[string]any{{"path": "a.go", "line": 1, "body": "x"}},
	}, nil)

	require.Error(t, err)
	var apiErr *api.Error
	require.ErrorAs(t, err, &apiErr)
	require.NotEqual(t, api.ReasonNotOwner, apiErr.Reason, "not_owner would send the CLI on to another chief")
}

// A linked worktree nested inside a repo is a worktree of its own, so a
// lead that wrote only there doesn't own a review of the outer repo.
func TestALeadThatWroteInANestedWorktreeDoesntOwnTheOuterRepo(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q", "-b", "feat/r")
	git("commit", "-q", "--allow-empty", "-m", "seed")
	nested := filepath.Join(repo, ".worktrees", "y")
	git("worktree", "add", "-q", nested, "-b", "other")
	file := filepath.Join(nested, "r.go")
	require.NoError(t, os.WriteFile(file, []byte("package r\n"), 0o644))
	input, err := json.Marshal(map[string]string{"file_path": file})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w1", Name: tools.WriteToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)

	_, err = h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), nil)

	requireReason(t, err, api.ReasonNotOwner)
}

func TestReviewGoesToALeadThatOnlyCommittedOnTheBranchNotOnAnother(t *testing.T) {
	tests := map[string]struct {
		committedOn string
		owns        bool
	}{
		"the reviewed branch": {committedOn: "feat/r", owns: true},
		"another branch":      {committedOn: "feat/other"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := startChief(t)
			_, leadID := chiefWithLead(t, h)
			repo := t.TempDir()
			git := func(tag string, args ...string) {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "git", args...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
				if tag != "" {
					cmd.Env = append(cmd.Env, "GIT_REFLOG_ACTION="+args[0]+" "+tag)
				}
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, string(out))
			}
			git("", "init", "-q", "-b", "feat/r")
			git("", "commit", "-q", "--allow-empty", "-m", "seed")
			git("", "checkout", "-q", "-B", tc.committedOn)
			git(shell.ReflogTag(leadID), "commit", "-q", "--allow-empty", "-m", "the lead's")
			git("", "checkout", "-q", "feat/r")
			input, err := json.Marshal(map[string]string{"command": "git commit", "working_dir": repo})
			require.NoError(t, err)
			_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
				Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "b1", Name: tools.BashToolName, Input: string(input), Finished: true}},
			})
			require.NoError(t, err)

			_, err = h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), nil)

			if tc.owns {
				require.NoError(t, err)
				return
			}
			requireReason(t, err, api.ReasonNotOwner)
		})
	}
}

func TestAReviewSentToTheChiefIsMarkedUntyped(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	rec := recordingSubmitter{Coordinator: f.Workspace.App().AgentCoordinator, inputs: make(chan agent.QueuedInput, 1)}
	f.Workspace.App().AgentCoordinator = rec
	h := serveFixture(t, f, func(s *apiserver.Server) { apiserver.TreatPeersAs(s, false) }, chief.ID)
	repo := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q", "-b", "feat/r").CombinedOutput()
	require.NoError(t, err, string(out))
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err = h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", false), &got)

	require.NoError(t, err)
	require.Equal(t, chief.ID, got.SessionID)
	in := <-rec.inputs
	require.Contains(t, in.Text, "name it after the domain")
	require.Equal(t, agent.QueuedInput{Text: in.Text, Untyped: true}, in, "the user didn't type the review's prompt")
}

type recordingLeadCaller struct {
	agent.Coordinator
	opts chan agent.MessageLeadOptions
}

func (r recordingLeadCaller) MessageLead(ctx context.Context, leadSessionID, text string, opts agent.MessageLeadOptions) (agent.LeadMessage, error) {
	r.opts <- opts
	return r.Coordinator.(agent.LeadCaller).MessageLead(ctx, leadSessionID, text, opts)
}

func (r recordingLeadCaller) CloseLead(ctx context.Context, leadSessionID string) (string, error) {
	return r.Coordinator.(agent.LeadCaller).CloseLead(ctx, leadSessionID)
}

func (r recordingLeadCaller) AnswerChiefAsk(ctx context.Context, id int64, text string) (string, error) {
	return r.Coordinator.(agent.LeadCaller).AnswerChiefAsk(ctx, id, text)
}

func (r recordingLeadCaller) DismissChiefAsk(ctx context.Context, id int64) error {
	return r.Coordinator.(agent.LeadCaller).DismissChiefAsk(ctx, id)
}

func TestAReviewSentThroughALeadIsMarkedUntyped(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	rec := recordingLeadCaller{Coordinator: f.Workspace.App().AgentCoordinator, opts: make(chan agent.MessageLeadOptions, 1)}
	f.Workspace.App().AgentCoordinator = rec
	h := serveFixture(t, f, func(s *apiserver.Server) { apiserver.TreatPeersAs(s, false) }, chief.ID)
	_, leadID, repo := leadOwningRepo(t, h)
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err = h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), &got)

	require.NoError(t, err)
	require.Equal(t, leadID, got.SessionID)
	require.Equal(t, agent.MessageLeadOptions{Untyped: true}, <-rec.opts, "the user didn't type the review, so a forward of it isn't what he asked")
}

func TestReviewGoesToALeadThatRemovedATrackedSubdirectory(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q", "-b", "feat/r")
	file := filepath.Join(repo, "pkg", "old", "r.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, []byte("package old\n"), 0o644))
	git("add", ".")
	git("commit", "-q", "-m", "seed")
	input, err := json.Marshal(map[string]string{"file_path": file})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w1", Name: tools.WriteToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Join(repo, "pkg")))
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err = h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), &got)

	require.NoError(t, err)
	require.Equal(t, leadID, got.SessionID, "a whole subdirectory the lead removed is still its write")
}

func TestReviewGoesToALeadThatGitRemovedATrackedSubdirectory(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q", "-b", "feat/r")
	file := filepath.Join(repo, "pkg", "old", "r.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, []byte("package old\n"), 0o644))
	git("add", ".")
	git("commit", "-q", "-m", "seed")
	input, err := json.Marshal(map[string]string{"file_path": file})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "w1", Name: tools.WriteToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	git("rm", "-q", "-r", "pkg")
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err = h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), &got)

	require.NoError(t, err)
	require.Equal(t, leadID, got.SessionID, "a subdirectory the lead staged the removal of is still its write")
}

func TestAReviewIsAnErrorWhenALeadsTaskCallCannotBeRead(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	f.Workspace.App().Sessions = unreadableTaskCalls{Service: f.Sessions}
	h := serveFixture(t, f, func(s *apiserver.Server) { apiserver.TreatPeersAs(s, false) }, chief.ID)
	_, leadID, repo := leadOwningRepo(t, h)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "t1", Name: agent.TaskToolName, Input: `{"prompt":"x"}`, Finished: true}},
	})
	require.NoError(t, err)
	h.f.Provider.Enqueue(branchfixtureText("noted"))

	var got api.ReviewResult
	_, err = h.client("revu").Call(t.Context(), "review.submit", review(repo, "feat/r", true), &got)

	require.ErrorContains(t, err, "find the review's owner")
	requireReason(t, err, api.ReasonInternal)
}
