package apiserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

type runner = func(ctx context.Context, dir string, args ...string) (string, error)

// startChiefWith is startChief reading changes with git and gh, giving a
// lead.artifacts read deadline (0 keeps the server's) and notes roots.
func startChiefWith(t *testing.T, git, gh runner, deadline time.Duration, notesRoots ...string) *harness {
	t.Helper()
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	f.Config.Config().Options.NotesRoots = notesRoots
	return serveFixture(t, f, func(s *apiserver.Server) {
		apiserver.TreatPeersAs(s, false)
		apiserver.ReadChangesWith(s, git, gh)
		if deadline > 0 {
			apiserver.ReadArtifactsWithin(s, deadline)
		}
	}, chief.ID)
}

// leadReport stores result as the report of a run of the lead, made at
// createdAt (Unix seconds).
func leadReport(t *testing.T, h *harness, leadID, callID, result string, createdAt int64) {
	t.Helper()
	require.NoError(t, h.f.Sessions.CreateSubagentCall(h.f.Context, session.SubagentCall{
		ID: callID, SessionID: leadID, Kind: session.SubagentCallResume, Background: true, State: session.SubagentCallCompleted,
	}))
	_, err := h.f.Conn.ExecContext(h.f.Context, "UPDATE subagent_calls SET result = ?, created_at = ? WHERE id = ?", result, createdAt, callID)
	require.NoError(t, err)
}

const prJSON = `{"number":%d,"url":"%s","state":"%s","isDraft":false,"baseRefName":"main","reviewDecision":"APPROVED","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"}]}`

func ghByArg(prs map[string]string) runner {
	return func(_ context.Context, _ string, args ...string) (string, error) {
		if out, ok := prs[args[len(args)-1]]; ok {
			return out, nil
		}
		return "", errors.New("gh: could not resolve to a PullRequest")
	}
}

func prOf(number int, state string) string {
	return fmt.Sprintf(prJSON, number, "https://github.com/tally/ferry/pull/"+strconv.Itoa(number), state)
}

func TestALeadsArtifactsListThePRsItsReportsNameThatNoChangeHolds(t *testing.T) {
	gh := ghByArg(map[string]string{
		"feat/y":                                 prOf(7, "OPEN"),
		"https://github.com/tally/ferry/pull/7":  prOf(7, "OPEN"),
		"https://github.com/tally/ferry/pull/8":  prOf(8, "MERGED"),
		"https://github.com/tally/ferry/pull/9":  prOf(9, "CLOSED"),
		"https://github.com/tally/ferry/pull/10": prOf(10, "OPEN"),
	})
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	dir := resolvedTempDir(t)
	file := repoWithFile(t, dir, "feat/y", "new.go")
	out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "remote", "add", "origin", "https://github.com/tally/ferry.git").CombinedOutput()
	require.NoError(t, err, string(out))
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 1000})
	leadReport(t, h, leadID, "msg-3$$call-3", "Merged https://github.com/tally/ferry/pull/8, then opened https://github.com/tally/ferry/pull/7 and https://github.com/tally/ferry/pull/10.", 300)
	leadReport(t, h, leadID, "msg-2$$call-2", "Opened https://github.com/tally/ferry/pull/9 and https://github.com/tally/ferry/pull/8.", 200)
	closeLead(t, h, leadID)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Changes, 1)
	require.Equal(t, 7, got.Changes[0].PR.Number)
	require.Equal(t, []api.PullRequest{
		{Number: 9, URL: "https://github.com/tally/ferry/pull/9", State: "closed", Base: "main", Checks: "success", ReviewDecision: "approved"},
		{Number: 8, URL: "https://github.com/tally/ferry/pull/8", State: "merged", Base: "main", Checks: "success", ReviewDecision: "approved"},
		{Number: 10, URL: "https://github.com/tally/ferry/pull/10", State: "open", Base: "main", Checks: "success", ReviewDecision: "approved"},
	}, got.PRs, "oldest report first, each once, leaving out the change's")
	require.False(t, got.Partial)
}

func TestAPRGHCannotReadIsStillListed(t *testing.T) {
	h := startChiefWith(t, apiserver.RunGit, ghByArg(map[string]string{"https://github.com/tally/ferry/pull/13": `{}`}), 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "See https://github.com/tally/ferry/pull/12/files and https://github.com/tally/ferry/pull/13.", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.PullRequest{
		{Number: 12, URL: "https://github.com/tally/ferry/pull/12"},
		{Number: 13, URL: "https://github.com/tally/ferry/pull/13"},
	}, got.PRs, "gh failed for 12 and read no number for 13")
	require.False(t, got.Partial, "gh's answers are whole, though it read no PR")
}

func blocking(calls *atomic.Int32) runner {
	return func(ctx context.Context, _ string, _ ...string) (string, error) {
		calls.Add(1)
		<-ctx.Done()
		return "", ctx.Err()
	}
}

func TestALeadsArtifactsKeepItsFilesWhenGitOutlastsTheDeadline(t *testing.T) {
	var calls atomic.Int32
	h := startChiefWith(t, blocking(&calls), blocking(&calls), time.Second)
	_, leadID := chiefWithLead(t, h)
	file := filepath.Join(resolvedTempDir(t), "a.go")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 7})
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/tally/ferry/pull/3", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.TouchedFile{{Path: file, FirstAt: 7, LastAt: 7, Edits: 1}}, got.Files)
	require.Empty(t, got.Changes)
	require.Equal(t, []api.PullRequest{{Number: 3, URL: "https://github.com/tally/ferry/pull/3"}}, got.PRs)
	require.Positive(t, calls.Load())
	require.True(t, got.Partial)
}

func TestALeadsArtifactsArePartialWhenOnlyAPRLookupOutlastsTheDeadline(t *testing.T) {
	var calls atomic.Int32
	h := startChiefWith(t, apiserver.RunGit, blocking(&calls), time.Second)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/tally/ferry/pull/3", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, int32(1), calls.Load())
	require.True(t, got.Partial)
}

func TestALeadsArtifactsArePartialWhenGitCannotReadAWorktree(t *testing.T) {
	git := func(context.Context, string, ...string) (string, error) {
		return "", errors.New("git rev-parse: exit status 128: fatal: unsafe repository")
	}
	h := startChiefWith(t, git, ghByArg(nil), 0)
	_, leadID := chiefWithLead(t, h)
	file := filepath.Join(resolvedTempDir(t), "a.go")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 7})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Files, 1)
	require.Empty(t, got.Changes)
	require.True(t, got.Partial)
}

func TestALeadsArtifactsAreFilesAndNamedPRsWhileEveryChangeReadIsTaken(t *testing.T) {
	var calls atomic.Int32
	h := startChiefWith(t, blocking(&calls), blocking(&calls), time.Second)
	release := apiserver.HoldChangeReads(h.s)
	t.Cleanup(release)
	_, leadID := chiefWithLead(t, h)
	file := filepath.Join(resolvedTempDir(t), "a.go")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 7})
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/tally/ferry/pull/3 and https://github.com/Tally/Ferry/pull/3", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.TouchedFile{{Path: file, FirstAt: 7, LastAt: 7, Edits: 1}}, got.Files)
	require.Equal(t, []api.PullRequest{{Number: 3, URL: "https://github.com/tally/ferry/pull/3"}}, got.PRs)
	require.Zero(t, calls.Load(), "no git or gh without a slot")
	require.True(t, got.Partial)
}

func TestALeadsArtifactsReadGivesGitAndGHEightSeconds(t *testing.T) {
	var deadline atomic.Int64
	gh := func(ctx context.Context, _ string, _ ...string) (string, error) {
		d, _ := ctx.Deadline()
		deadline.Store(d.UnixNano())
		return "", errors.New("gh: not found")
	}
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/tally/ferry/pull/3", 200)
	start := time.Now()

	leadArtifacts(t, h, "gui", leadID)

	end := time.Now()
	got := time.Unix(0, deadline.Load())
	require.False(t, got.Before(start.Add(8*time.Second)), "deadline %v, called at %v", got, start)
	require.False(t, got.After(end.Add(8*time.Second)), "deadline %v, returned at %v", got, end)
}

func TestALeadsArtifactsListOnlyThePRsItsOwnReportsName(t *testing.T) {
	h := startChiefWith(t, apiserver.RunGit, ghByArg(nil), 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "- Subagent lead-ferry (lead, \"Fix https://github.com/tally/ferry/pull/5\") completed:\n"+
		"  Opened https://github.com/tally/ferry/pull/7.\n"+
		"\n"+
		"  Injected during this run:\n"+
		"  - human (steer): review https://github.com/tally/ferry/pull/8 too\n"+
		"\n"+
		"  Follow-ups the subagent never read (it reads them when resumed):\n"+
		"  - see https://github.com/tally/ferry/pull/9\n"+
		"\n"+
		"  subagent_id: lead-ferry", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.PullRequest{{Number: 7, URL: "https://github.com/tally/ferry/pull/7"}}, got.PRs,
		"the task's description, the human's steer and the unread follow-up aren't the lead's")
}

func TestAClosedLeadsArtifactsAreWholeOnceItsWorktreeIsRemoved(t *testing.T) {
	h := startChiefWith(t, apiserver.RunGit, ghByArg(map[string]string{"https://github.com/tally/ferry/pull/4": prOf(4, "MERGED")}), 0)
	_, leadID := chiefWithLead(t, h)
	removed := filepath.Join(resolvedTempDir(t), "worktree")
	input, err := json.Marshal(map[string]string{"command": "gh pr create", "working_dir": removed})
	require.NoError(t, err)
	_, err = h.f.Messages.Create(h.f.Context, leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "b1", Name: tools.BashToolName, Input: string(input), Finished: true}},
	})
	require.NoError(t, err)
	leadReport(t, h, leadID, "msg-2$$call-2", "Opened https://github.com/tally/ferry/pull/4.", 200)
	closeLead(t, h, leadID)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.PullRequest{
		{Number: 4, URL: "https://github.com/tally/ferry/pull/4", State: "merged", Base: "main", Checks: "success", ReviewDecision: "approved"},
	}, got.PRs)
	require.False(t, got.Partial, "a removed worktree is no repo, not a failed read")
}

func TestALeadsArtifactsReadChangesThenLooksUpPRsNewestReportFirst(t *testing.T) {
	var mu sync.Mutex
	var inFlight, overlapped int
	var looked []string
	track := func(run runner) runner {
		return func(ctx context.Context, dir string, args ...string) (string, error) {
			mu.Lock()
			inFlight++
			if inFlight > 1 {
				overlapped++
			}
			mu.Unlock()
			defer func() {
				mu.Lock()
				inFlight--
				mu.Unlock()
			}()
			return run(ctx, dir, args...)
		}
	}
	gh := func(ctx context.Context, dir string, args ...string) (string, error) {
		mu.Lock()
		looked = append(looked, args[len(args)-1])
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		return ghByArg(nil)(ctx, dir, args...)
	}
	h := startChiefWith(t, track(apiserver.RunGit), track(gh), 0)
	_, leadID := chiefWithLead(t, h)
	file := repoWithFile(t, resolvedTempDir(t), "feat/y", "new.go")
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 1000})
	leadReport(t, h, leadID, "msg-3$$call-3", "https://github.com/tally/ferry/pull/3 https://github.com/tally/ferry/pull/4", 300)
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/tally/ferry/pull/1 https://github.com/tally/ferry/pull/2", 200)
	closeLead(t, h, leadID)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Changes, 1)
	require.Zero(t, overlapped, "git and gh ran at once")
	require.Equal(t, []string{
		"https://github.com/tally/ferry/pull/4", "https://github.com/tally/ferry/pull/3",
		"https://github.com/tally/ferry/pull/2", "https://github.com/tally/ferry/pull/1",
	}, looked)
	require.Len(t, got.PRs, 4)
	require.Equal(t, 1, got.PRs[0].Number, "listed oldest report first")
}

func TestALeadsArtifactsListAPRNamedInAnotherCaseOnce(t *testing.T) {
	gh := ghByArg(map[string]string{"feat/y": prOf(7, "OPEN")})
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	dir := resolvedTempDir(t)
	file := repoWithFile(t, dir, "feat/y", "new.go")
	out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "remote", "add", "origin", "https://github.com/tally/ferry.git").CombinedOutput()
	require.NoError(t, err, string(out))
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 1000})
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/Tally/Ferry/pull/7 https://github.com/Tally/Ferry/pull/8 https://github.com/tally/ferry/pull/8", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, 7, got.Changes[0].PR.Number)
	require.Equal(t, []api.PullRequest{{Number: 8, URL: "https://github.com/Tally/Ferry/pull/8"}}, got.PRs)
}

func TestALeadsArtifactsArePartialWhenGHCannotLookAPRUp(t *testing.T) {
	gh := func(_ context.Context, _ string, args ...string) (string, error) {
		if args[len(args)-1] == "https://github.com/tally/ferry/pull/5" {
			return "", errors.New("gh pr: exit status 1: HTTP 403: API rate limit exceeded")
		}
		return "", errors.New("gh pr: exit status 1: GraphQL: Could not resolve to a PullRequest with the number of 6.")
	}
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/tally/ferry/pull/5 https://github.com/tally/ferry/pull/6", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.PullRequest{
		{Number: 5, URL: "https://github.com/tally/ferry/pull/5"},
		{Number: 6, URL: "https://github.com/tally/ferry/pull/6"},
	}, got.PRs)
	require.True(t, got.Partial, "gh couldn't look 5 up, so its state is unknown")
}

func TestALeadsArtifactsListAPROnlyARecordedChangeHolds(t *testing.T) {
	notes := resolvedTempDir(t)
	gh := ghByArg(map[string]string{"main": prOf(7, "OPEN"), "https://github.com/tally/ferry/pull/7": prOf(7, "OPEN")})
	h := startChiefWith(t, apiserver.RunGit, gh, 0, notes)
	_, leadID := chiefWithLead(t, h)
	file := repoWithFile(t, notes, "main", "finding.md")
	out, err := exec.CommandContext(t.Context(), "git", "-C", notes, "remote", "add", "origin", "https://github.com/tally/ferry.git").CombinedOutput()
	require.NoError(t, err, string(out))
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 1000})
	leadReport(t, h, leadID, "msg-2$$call-2", "Opened https://github.com/tally/ferry/pull/7.", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Empty(t, got.Changes)
	require.Len(t, got.Recorded, 1)
	require.Equal(t, 7, got.Recorded[0].PR.Number)
	require.Equal(t, []api.PullRequest{
		{Number: 7, URL: "https://github.com/tally/ferry/pull/7", State: "open", Base: "main", Checks: "success", ReviewDecision: "approved"},
	}, got.PRs, "no returned change holds it")
}

func TestALeadsArtifactsKeepTheURLItsReportNamesOnAPRGHRead(t *testing.T) {
	gh := ghByArg(map[string]string{"https://github.com/Tally/Ferry/pull/8": prOf(8, "MERGED")})
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "Merged https://github.com/Tally/Ferry/pull/8.", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.PullRequest{
		{Number: 8, URL: "https://github.com/Tally/Ferry/pull/8", State: "merged", Base: "main", Checks: "success", ReviewDecision: "approved"},
	}, got.PRs, "a client matches the PR to the report's text by its URL")
}

func TestALeadsArtifactsLookUpOnlyTheEightNewestNamedPRs(t *testing.T) {
	var mu sync.Mutex
	var looked []string
	prs := map[string]string{}
	var report string
	for n := 1; n <= 10; n++ {
		url := "https://github.com/tally/ferry/pull/" + strconv.Itoa(n)
		prs[url] = prOf(n, "MERGED")
		report += url + " "
	}
	gh := func(ctx context.Context, dir string, args ...string) (string, error) {
		mu.Lock()
		looked = append(looked, args[len(args)-1])
		mu.Unlock()
		return ghByArg(prs)(ctx, dir, args...)
	}
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", report, 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, looked, 8)
	require.NotContains(t, looked, "https://github.com/tally/ferry/pull/1")
	require.NotContains(t, looked, "https://github.com/tally/ferry/pull/2")
	require.Len(t, got.PRs, 10)
	require.Equal(t, []api.PullRequest{
		{Number: 1, URL: "https://github.com/tally/ferry/pull/1"},
		{Number: 2, URL: "https://github.com/tally/ferry/pull/2"},
	}, got.PRs[:2], "the oldest named aren't looked up")
	require.Equal(t, "merged", got.PRs[2].State)
	require.False(t, got.Partial, "leaving the oldest unlooked-up is no failed read")
}

func TestALeadsArtifactsArePartialWhenGHCannotLookAChangesPRUp(t *testing.T) {
	gh := func(context.Context, string, ...string) (string, error) {
		return "", errors.New("gh pr: exit status 1: HTTP 403: API rate limit exceeded")
	}
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	dir := resolvedTempDir(t)
	file := repoWithFile(t, dir, "feat/y", "new.go")
	out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "remote", "add", "origin", "https://github.com/tally/ferry.git").CombinedOutput()
	require.NoError(t, err, string(out))
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 1000})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Changes, 1)
	require.NotEmpty(t, got.Changes[0].PRError)
	require.True(t, got.Partial, "gh couldn't tell whether the change's branch has a PR")
}

func TestALeadsArtifactsAreWholeWhenAChangesBranchHasNoPR(t *testing.T) {
	gh := func(context.Context, string, ...string) (string, error) {
		return "", errors.New("gh pr: exit status 1: no pull requests found for branch \"feat/y\"")
	}
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	dir := resolvedTempDir(t)
	file := repoWithFile(t, dir, "feat/y", "new.go")
	out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "remote", "add", "origin", "https://github.com/tally/ferry.git").CombinedOutput()
	require.NoError(t, err, string(out))
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 1000})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Changes, 1)
	require.Nil(t, got.Changes[0].PR)
	require.False(t, got.Partial)
}

func TestALeadsArtifactsLookUpAPRByItsLatestMention(t *testing.T) {
	var mu sync.Mutex
	var looked []string
	prs := map[string]string{}
	var older string
	for n := 1; n <= 9; n++ {
		url := "https://github.com/tally/ferry/pull/" + strconv.Itoa(n)
		prs[url] = prOf(n, "MERGED")
		older += url + " "
	}
	gh := func(ctx context.Context, dir string, args ...string) (string, error) {
		mu.Lock()
		looked = append(looked, args[len(args)-1])
		mu.Unlock()
		return ghByArg(prs)(ctx, dir, args...)
	}
	h := startChiefWith(t, apiserver.RunGit, gh, 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", older, 200)
	leadReport(t, h, leadID, "msg-3$$call-3", "Still waiting on https://github.com/tally/ferry/pull/1.", 300)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, looked, 8)
	require.Equal(t, "https://github.com/tally/ferry/pull/1", looked[0], "named last, so looked up first")
	require.NotContains(t, looked, "https://github.com/tally/ferry/pull/2")
	require.Len(t, got.PRs, 9)
	require.Equal(t, api.PullRequest{Number: 1, URL: "https://github.com/tally/ferry/pull/1", State: "merged", Base: "main", Checks: "success", ReviewDecision: "approved"}, got.PRs[0], "listed where first named")
	require.Equal(t, api.PullRequest{Number: 2, URL: "https://github.com/tally/ferry/pull/2"}, got.PRs[1])
}

func TestALeadsArtifactsSkipAPRNumberTooLargeToRead(t *testing.T) {
	h := startChiefWith(t, apiserver.RunGit, ghByArg(nil), 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/tally/ferry/pull/99999999999999999999 https://github.com/tally/ferry/pull/7", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.PullRequest{{Number: 7, URL: "https://github.com/tally/ferry/pull/7"}}, got.PRs)
}

func TestALeadsArtifactsArePartialWhenGitCannotDiffAChange(t *testing.T) {
	git := func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "diff" {
			return "", errors.New("git diff: signal: killed")
		}
		return apiserver.RunGit(ctx, dir, args...)
	}
	h := startChiefWith(t, git, ghByArg(nil), 0)
	_, leadID := chiefWithLead(t, h)
	dir := resolvedTempDir(t)
	file := repoWithFile(t, dir, "feat/y", "a.go")
	out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "seed").CombinedOutput()
	require.NoError(t, err, string(out))
	createFileCall(t, h, leadID, fileCall{id: "w1", tool: tools.WriteToolName, path: file, startedAt: 1000})

	got := leadArtifacts(t, h, "gui", leadID)

	require.Len(t, got.Changes, 1)
	require.True(t, got.Partial, "the change's files may be short")
}

func TestALeadsArtifactsStopLookingPRsUpOnceTheDeadlinePasses(t *testing.T) {
	var calls atomic.Int32
	h := startChiefWith(t, apiserver.RunGit, blocking(&calls), time.Second)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "https://github.com/tally/ferry/pull/3 https://github.com/tally/ferry/pull/4 https://github.com/tally/ferry/pull/5", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, int32(1), calls.Load())
	require.Len(t, got.PRs, 3)
	require.True(t, got.Partial)
}

func TestALeadsArtifactsListOnlyGitHubPRLinks(t *testing.T) {
	h := startChiefWith(t, apiserver.RunGit, ghByArg(nil), 0)
	_, leadID := chiefWithLead(t, h)
	leadReport(t, h, leadID, "msg-2$$call-2", "- Subagent lead-ferry (lead, \"Fix it\") completed:\n"+
		"  See https://github.com/tally/ferry/issues/2, https://mirror.example/https://github.com/tally/ferry/pull/3, "+
		"https://github.com.example/tally/ferry/pull/4 and (https://github.com/tally/ferry/pull/7).\n"+
		"\n"+
		"  subagent_id: lead-ferry", 200)

	got := leadArtifacts(t, h, "gui", leadID)

	require.Equal(t, []api.PullRequest{{Number: 7, URL: "https://github.com/tally/ferry/pull/7"}}, got.PRs,
		"a GitHub path inside another host's link isn't a GitHub pull request")
}
