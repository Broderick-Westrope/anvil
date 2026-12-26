package apiserver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

var errNoPR = errors.New("no pull requests found for branch")

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func clonedRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	seed := filepath.Join(root, "seed")
	gitIn(t, root, "init", "-q", "--bare", "-b", "main", remote)
	gitIn(t, root, "init", "-q", "-b", "main", seed)
	require.NoError(t, os.WriteFile(filepath.Join(seed, "a.go"), []byte("package a\n"), 0o644))
	gitIn(t, seed, "add", ".")
	gitIn(t, seed, "commit", "-q", "-m", "seed")
	gitIn(t, seed, "push", "-q", remote, "main")
	clone := filepath.Join(root, "clone")
	gitIn(t, root, "clone", "-q", remote, clone)
	gitIn(t, clone, "checkout", "-q", "-b", "feat/x")
	return clone
}

func TestChangesOfABranchCountOnlyTheLeadsFiles(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	commitAs(t, clone, leadTag, 3000, "a.go", "package a\n\nfunc A() {}\n")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "b.go"), []byte("package a\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "other.go"), []byte("package a\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) { return "", errNoPR }}

	got := r.changes(t.Context(), []string{filepath.Join(clone, "b.go")}, nil, leadTag)

	require.Len(t, got, 1)
	c := got[0]
	resolved, err := filepath.EvalSymlinks(clone)
	require.NoError(t, err)
	require.Equal(t, resolved, c.Worktree)
	require.Equal(t, "feat/x", c.Branch)
	require.Equal(t, "main", c.Base)
	require.False(t, c.OnDefaultBranch)
	require.Equal(t, 1, *c.Ahead)
	require.Equal(t, 1, *c.Unpushed)
	require.Equal(t, 2, c.Uncommitted, "b.go and other.go are untracked")
	require.Len(t, c.Files, 2, "other.go isn't the lead's")
	require.Equal(t, "a.go", c.Files[0].Path)
	require.Equal(t, 2, c.Files[0].Added)
	require.Nil(t, c.PR)
}

func TestChangesOnTheDefaultBranchAreFlagged(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	gitIn(t, clone, "checkout", "-q", "main")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package b\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) { return "", errNoPR }}

	got := r.changes(t.Context(), []string{filepath.Join(clone, "a.go")}, nil, leadTag)

	require.Len(t, got, 1)
	require.True(t, got[0].OnDefaultBranch)
}

func TestChangesReadAPullRequest(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package c\n"), 0o644))
	gh := func(context.Context, string, ...string) (string, error) {
		return `{"number":231,"url":"https://github.com/o/r/pull/231","state":"OPEN","isDraft":true,"baseRefName":"main","reviewDecision":"APPROVED","statusCheckRollup":[{"conclusion":"SUCCESS","status":"COMPLETED"},{"conclusion":"","status":"IN_PROGRESS"}]}`, nil
	}
	r := changeReader{git: runGit, gh: gh}

	got := r.changes(t.Context(), []string{filepath.Join(clone, "a.go")}, nil, leadTag)

	require.NotNil(t, got[0].PR)
	require.Equal(t, 231, got[0].PR.Number)
	require.Equal(t, "open", got[0].PR.State)
	require.True(t, got[0].PR.Draft)
	require.Equal(t, "pending", got[0].PR.Checks)
	require.Equal(t, "approved", got[0].PR.ReviewDecision)
}

func TestChangesSkipPathsOutsideARepo(t *testing.T) {
	t.Parallel()
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) { return "", errNoPR }}

	require.Empty(t, r.changes(t.Context(), []string{filepath.Join(t.TempDir(), "x.go")}, nil, leadTag))
}

func TestChangesOnAnUnpushedRepoDefaultBranchAreFlagged(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "master")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "notes.md"), []byte("x\n"), 0o644))
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "seed")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "notes.md"), []byte("y\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) { return "", errNoPR }}

	got := r.changes(t.Context(), []string{filepath.Join(repo, "notes.md")}, nil, leadTag)

	require.Len(t, got, 1)
	require.True(t, got[0].OnDefaultBranch, "a hub topic repo on master is never a review owner")
	require.Empty(t, got[0].Base)
}

func TestRouteKeySkipsGitHub(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package d\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) {
		t.Error("routing must not ask gh")
		return "", errNoPR
	}}

	branch, onDefault, err := r.routeKey(t.Context(), clone)

	require.NoError(t, err)
	require.Equal(t, "feat/x", branch)
	require.False(t, onDefault)
}

func TestARouteKeyOutsideARepoIsAnError(t *testing.T) {
	t.Parallel()

	_, _, err := changeReader{git: runGit, gh: noPR}.routeKey(t.Context(), t.TempDir())

	require.Error(t, err, "routing must not read a git failure as no branch")
}

func TestADetachedWorktreeHasNoRouteBranch(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	gitIn(t, clone, "checkout", "-q", "--detach")

	branch, onDefault, err := changeReader{git: runGit, gh: noPR}.routeKey(t.Context(), clone)

	require.NoError(t, err)
	require.Empty(t, branch)
	require.False(t, onDefault)
}

func TestPullRequestChecksReadStatusContexts(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		rollup string
		want   string
	}{
		"a pending status":      {rollup: `[{"state":"PENDING"}]`, want: "pending"},
		"a failed status":       {rollup: `[{"state":"FAILURE"},{"status":"COMPLETED","conclusion":"SUCCESS"}]`, want: "failure"},
		"an erroring status":    {rollup: `[{"state":"ERROR"}]`, want: "failure"},
		"a startup failure":     {rollup: `[{"status":"COMPLETED","conclusion":"STARTUP_FAILURE"}]`, want: "failure"},
		"all passed":            {rollup: `[{"state":"SUCCESS"},{"status":"COMPLETED","conclusion":"SUCCESS"}]`, want: "success"},
		"failure beats pending": {rollup: `[{"status":"IN_PROGRESS"},{"state":"FAILURE"}]`, want: "failure"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gh := func(context.Context, string, ...string) (string, error) {
				return `{"number":1,"url":"u","state":"OPEN","statusCheckRollup":` + tc.rollup + `}`, nil
			}
			pr, err := changeReader{git: runGit, gh: gh}.pullRequest(t.Context(), t.TempDir(), "b")
			require.NoError(t, err)
			require.Equal(t, tc.want, pr.Checks)
		})
	}
}

func TestABranchNamedLikeAFlagIsLookedUpAsABranch(t *testing.T) {
	t.Parallel()
	var asked []string
	gh := func(_ context.Context, _ string, args ...string) (string, error) {
		asked = args
		return "", errNoPR
	}

	_, err := changeReader{git: runGit, gh: gh}.pullRequest(t.Context(), t.TempDir(), "--help")

	require.NoError(t, err)
	require.Equal(t, []string{"pr", "view", "--json", "number,url,state,isDraft,baseRefName,reviewDecision,statusCheckRollup", "--", "--help"}, asked)
}

func TestAGhFailureIsAPRErrorNotNoPR(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package e\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) {
		return "", errors.New("gh pr: exit status 4: gh auth login required")
	}}

	got := r.changes(t.Context(), []string{filepath.Join(clone, "a.go")}, nil, leadTag)

	require.Nil(t, got[0].PR)
	require.Contains(t, got[0].PRError, "auth login")

	r.gh = func(context.Context, string, ...string) (string, error) { return "", errNoPR }
	require.Empty(t, r.changes(t.Context(), []string{filepath.Join(clone, "a.go")}, nil, leadTag)[0].PRError, "no PR isn't an error")
}

func noPR(context.Context, string, ...string) (string, error) { return "", errNoPR }

func TestChangesInALinkedWorktreeNameTheMainRepo(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	linked := filepath.Join(t.TempDir(), "linked")
	gitIn(t, clone, "worktree", "add", "-q", "-b", "feat/linked", linked)
	require.NoError(t, os.WriteFile(filepath.Join(linked, "a.go"), []byte("package l\n"), 0o644))

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), []string{filepath.Join(linked, "a.go")}, nil, leadTag)

	require.Len(t, got, 1)
	wantRepo, err := filepath.EvalSymlinks(clone)
	require.NoError(t, err)
	wantWorktree, err := filepath.EvalSymlinks(linked)
	require.NoError(t, err)
	require.Equal(t, wantWorktree, got[0].Worktree)
	require.Equal(t, wantRepo, got[0].Repo)
	require.Equal(t, "feat/linked", got[0].Branch)
}

func TestChangesCompareAgainstThePullRequestsBase(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		base string
		want string
	}{
		"a PR naming its base":    {base: "develop", want: "develop"},
		"a PR without a base ref": {base: "", want: "main"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clone := clonedRepo(t)
			require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package f\n"), 0o644))
			gh := func(context.Context, string, ...string) (string, error) {
				return `{"number":7,"url":"u","state":"OPEN","baseRefName":"` + tc.base + `"}`, nil
			}

			got := changeReader{git: runGit, gh: gh}.changes(t.Context(), []string{filepath.Join(clone, "a.go")}, nil, leadTag)

			require.Equal(t, tc.want, got[0].Base)
		})
	}
}

func TestChangesOnACleanWorktreeHaveNothingUncommitted(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package g\n"), 0o644))
	gitIn(t, clone, "commit", "-q", "-am", "change a")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), []string{filepath.Join(clone, "a.go")}, nil, leadTag)

	require.Zero(t, got[0].Uncommitted)
	require.Equal(t, 1, *got[0].Ahead)
}

func TestTheConfiguredDefaultBranchIsADefaultBranch(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "trunk")
	gitIn(t, repo, "config", "init.defaultBranch", "trunk")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "notes.md"), []byte("x\n"), 0o644))
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "seed")
	r := changeReader{git: runGit, gh: noPR}

	_, onDefault, err := r.routeKey(t.Context(), repo)

	require.NoError(t, err)
	require.True(t, onDefault)
}

func TestRouteKeyFlagsTheDefaultBranch(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	gitIn(t, clone, "checkout", "-q", "main")

	branch, onDefault, err := changeReader{git: runGit, gh: noPR}.routeKey(t.Context(), clone)

	require.NoError(t, err)
	require.Equal(t, "main", branch)
	require.True(t, onDefault)
}

func TestChangesKeepReadingPastFilesOutsideTheWorktree(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package h\n"), 0o644))
	resolved, err := filepath.EvalSymlinks(clone)
	require.NoError(t, err)
	elsewhere := t.TempDir()
	git := func(ctx context.Context, dir string, args ...string) (string, error) {
		if slices.Equal(args, []string{"rev-parse", "--show-toplevel"}) && dir == elsewhere {
			return clone, nil
		}
		return runGit(ctx, dir, args...)
	}
	r := changeReader{git: git, gh: noPR}

	got := r.changes(t.Context(), []string{
		filepath.Join(t.TempDir(), "no-repo.go"),
		filepath.Join(elsewhere, "outside.go"),
		filepath.Join(clone, "a.go"),
	}, nil, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, resolved, got[0].Worktree)
	require.Equal(t, []api.ChangedFile{{Path: "a.go", Added: 1, Deleted: 1}}, got[0].Files,
		"a file git places in the worktree but that lies outside it isn't the worktree's")
}

func TestChangedFilesSkipLinesAndFilesTheyCantRead(t *testing.T) {
	t.Parallel()
	top := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(top, "new.go"), []byte("a\nb\n"), 0o644))
	git := func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "diff":
			return "not numstat\x001\t2\tkept.go\x00", nil
		case "ls-files":
			return "gone.go\x00new.go\x00", nil
		}
		return "", errors.New("unexpected git " + args[0])
	}

	got, err := changeReader{git: git}.files(t.Context(), top, []string{"kept.go", "gone.go", "new.go"}, ownCommits{})

	require.NoError(t, err)
	require.Equal(t, []api.ChangedFile{{Path: "kept.go", Added: 1, Deleted: 2}, {Path: "new.go", Added: 2}}, got)
}

func TestChangeReadsNeverRunTheReposFsmonitor(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(t.TempDir(), "fsmonitor.sh")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755))
	gitIn(t, clone, "config", "core.fsmonitor", hook)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package f\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) { return "", errNoPR }}

	r.changes(t.Context(), []string{filepath.Join(clone, "a.go")}, nil, leadTag)

	require.NoFileExists(t, marker, "a lead could set core.fsmonitor; the chief must not run it")
}

func TestChangesKeepNonASCIIPaths(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	tracked := filepath.Join(clone, "a.go")
	require.NoError(t, os.WriteFile(tracked, []byte("package g\n\nvar x = 1\n"), 0o644))
	untracked := filepath.Join(clone, "café.md")
	require.NoError(t, os.WriteFile(untracked, []byte("one\ntwo\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) { return "", errNoPR }}

	got := r.changes(t.Context(), []string{tracked, untracked}, nil, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, []api.ChangedFile{{Path: "a.go", Added: 3, Deleted: 1}, {Path: "café.md", Added: 2}}, got[0].Files)
}

func TestARepoWithoutARemoteHasNoPRAndNoPRError(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "feat/z")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "z.go"), []byte("package z\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) {
		t.Error("a repo with no remote has nothing for gh to find")
		return "", errors.New("no git remotes found")
	}}

	got := r.changes(t.Context(), []string{filepath.Join(repo, "z.go")}, nil, leadTag)

	require.Empty(t, got[0].PRError)
	require.Nil(t, got[0].PR)
}

func TestUntrackedFilesThatArentRegularAreNotRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a symlink to /dev/zero")
	}
	t.Parallel()
	clone := clonedRepo(t)
	link := filepath.Join(clone, "zero.txt")
	require.NoError(t, os.Symlink("/dev/zero", link))
	kept := filepath.Join(clone, "kept.txt")
	require.NoError(t, os.WriteFile(kept, []byte("a\n"), 0o644))
	r := changeReader{git: runGit, gh: func(context.Context, string, ...string) (string, error) { return "", errNoPR }}

	got := r.changes(t.Context(), []string{link, kept}, nil, leadTag)

	require.Equal(t, []api.ChangedFile{{Path: "kept.txt", Added: 1}}, got[0].Files)
}

func TestAFileWhoseWorktreeIsRemovedIsNoChangeOfTheRepoAroundIt(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	r := changeReader{git: runGit, gh: noPR}

	got := r.changes(t.Context(), []string{filepath.Join(clone, ".worktrees", "x", "a.go")}, nil, leadTag)

	require.Empty(t, got)
}

func TestAFileInASubdirectoryTheLeadRemovedIsADeletion(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	old := filepath.Join(clone, "pkg", "old")
	require.NoError(t, os.MkdirAll(old, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(old, "b.go"), []byte("package old\n"), 0o644))
	gitIn(t, clone, "add", ".")
	gitIn(t, clone, "commit", "-q", "-m", "add pkg/old")
	require.NoError(t, os.RemoveAll(filepath.Join(clone, "pkg")))
	r := changeReader{git: runGit, gh: noPR}

	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package b\n"), 0o644))

	got := r.changes(t.Context(), []string{filepath.Join(old, "untracked.go"), filepath.Join(old, "b.go"), filepath.Join(clone, "a.go")}, nil, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, []api.ChangedFile{{Path: "a.go", Added: 1, Deleted: 1}, {Path: "pkg/old/b.go", Deleted: 1}}, got[0].Files)
}

func TestAFileInASubdirectoryTheLeadGitRemovedIsADeletion(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	old := filepath.Join(clone, "pkg", "old")
	require.NoError(t, os.MkdirAll(old, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(old, "b.go"), []byte("package old\n"), 0o644))
	gitIn(t, clone, "add", ".")
	gitIn(t, clone, "commit", "-q", "-m", "add pkg/old")
	gitIn(t, clone, "rm", "-q", "-r", "pkg")
	r := changeReader{git: runGit, gh: noPR}

	got := r.changes(t.Context(), []string{filepath.Join(old, "untracked.go"), filepath.Join(old, "b.go")}, nil, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, []api.ChangedFile{{Path: "pkg/old/b.go", Deleted: 1}}, got[0].Files)
}

func TestWorktreesKeepListingTrackedFilesPastAnIndexGitCouldntRead(t *testing.T) {
	t.Parallel()
	var removed []string
	for range 2 {
		clone := clonedRepo(t)
		gone := filepath.Join(clone, "gone")
		require.NoError(t, os.MkdirAll(gone, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(gone, "a.go"), []byte("package gone\n"), 0o644))
		gitIn(t, clone, "add", ".")
		gitIn(t, clone, "commit", "-q", "-m", "add gone")
		require.NoError(t, os.RemoveAll(gone))
		removed = append(removed, filepath.Join(gone, "a.go"))
	}
	var lists atomic.Int32
	git := func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "ls-files" && lists.Add(1) == 1 {
			return "", errors.New("git ls-files: signal: killed")
		}
		return runGit(ctx, dir, args...)
	}

	got, err := changeReader{git: git, gh: noPR}.worktrees(t.Context(), removed)

	require.ErrorContains(t, err, "list the tracked files of")
	require.Len(t, got, 1)
}

func TestWorktreesKeepListingTrackedFilesPastAHeadGitCouldntList(t *testing.T) {
	t.Parallel()
	var removed []string
	for range 2 {
		clone := clonedRepo(t)
		gone := filepath.Join(clone, "gone")
		require.NoError(t, os.MkdirAll(gone, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(gone, "a.go"), []byte("package gone\n"), 0o644))
		gitIn(t, clone, "add", ".")
		require.NoError(t, os.RemoveAll(gone))
		removed = append(removed, filepath.Join(gone, "a.go"))
	}
	var lists atomic.Int32
	git := func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "ls-tree" && lists.Add(1) == 1 {
			return "", errors.New("git ls-tree: signal: killed")
		}
		return runGit(ctx, dir, args...)
	}

	got, err := changeReader{git: git, gh: noPR}.worktrees(t.Context(), removed)

	require.ErrorContains(t, err, "list the committed files of")
	require.Len(t, got, 1)
}

func TestWorktreesPlaceAnIndexedFileOfARemovedDirectoryBeforeTheFirstCommit(t *testing.T) {
	t.Parallel()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	gitIn(t, repo, "init", "-q")
	gone := filepath.Join(repo, "gone")
	require.NoError(t, os.MkdirAll(gone, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(gone, "a.go"), []byte("package gone\n"), 0o644))
	gitIn(t, repo, "add", ".")
	require.NoError(t, os.RemoveAll(gone))

	got, err := changeReader{git: runGit, gh: noPR}.worktrees(t.Context(), []string{filepath.Join(gone, "a.go")})

	require.NoError(t, err)
	require.Equal(t, map[string][]string{repo: {filepath.Join("gone", "a.go")}}, got)
}

func TestAWrittenFileNamedLikePathspecMagicSelectsOnlyItself(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a file name with a colon")
	}
	t.Parallel()
	clone := clonedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package m\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "other.go"), []byte("package m\n"), 0o644))
	magic := filepath.Join(clone, ":(glob)*")
	require.NoError(t, os.WriteFile(magic, []byte("x\n"), 0o644))
	r := changeReader{git: runGit, gh: noPR}

	got := r.changes(t.Context(), []string{magic}, nil, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, []api.ChangedFile{{Path: ":(glob)*", Added: 1}}, got[0].Files)
}

// Review routing must not guess, so a directory git couldn't place is an
// error, while a file in no repo simply lies in no worktree.
func TestWorktreesReportDirectoriesGitCouldntPlace(t *testing.T) {
	t.Parallel()
	failing := func(err error) func(context.Context, string, ...string) (string, error) {
		return func(context.Context, string, ...string) (string, error) { return "", err }
	}
	tests := map[string]struct {
		git     func(context.Context, string, ...string) (string, error)
		wantErr string
	}{
		"outside any repo": {git: failing(errors.New("git rev-parse: exit status 128: fatal: not a git repository"))},
		"git failed":       {git: failing(errors.New("git rev-parse: signal: killed")), wantErr: "find the worktree of"},
		"an unresolvable toplevel": {
			git:     func(context.Context, string, ...string) (string, error) { return "/no/such/toplevel", nil },
			wantErr: "find the worktree of",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := changeReader{git: tc.git, gh: noPR}

			got, err := r.worktrees(t.Context(), []string{filepath.Join(t.TempDir(), "a.go")})

			require.Empty(t, got)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

func TestAReadReportsSiblingWorktreesGitCouldntList(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.go"), []byte("package b\n"), 0o644))
	git := func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "worktree" {
			return "", errors.New("git worktree: signal: killed")
		}
		return runGit(ctx, dir, args...)
	}

	got, err := changeReader{git: git, gh: noPR}.read(t.Context(), []string{filepath.Join(clone, "a.go")}, nil, leadTag)

	require.ErrorContains(t, err, "list the worktrees of")
	require.Len(t, got, 1)
}

// changes is read without its error, for tests about what it finds.
func (r changeReader) changes(ctx context.Context, files, dirs []string, tag string) []api.LeadChange {
	got, _ := r.read(ctx, files, dirs, tag)
	return got
}

func TestAChangeCommandEndsSoonAfterItsDeadlineThoughAGrandchildHoldsItsOutput(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()

	_, err := run(ctx, t.TempDir(), "sh", "-c", "sleep 5; true")

	require.Error(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
}
