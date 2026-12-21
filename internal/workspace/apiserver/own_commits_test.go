package apiserver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

var leadTag = shell.ReflogTag("lead-1")

func gitAs(t *testing.T, dir, tag string, at int64, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	when := "@" + strconv.FormatInt(at, 10) + " +0000"
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_DATE="+when, "GIT_COMMITTER_DATE="+when)
	if tag != "" {
		cmd.Env = append(cmd.Env, "GIT_REFLOG_ACTION="+args[0]+" "+tag)
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

func commitAs(t *testing.T, dir, tag string, at int64, file, content string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644))
	gitAs(t, dir, tag, at, "add", file)
	gitAs(t, dir, tag, at, "commit", "-q", "-m", "write "+file)
	return gitAs(t, dir, "", at, "rev-parse", "HEAD")
}

func notesRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	gitAs(t, repo, "", 1000, "init", "-q", "-b", "master")
	commitAs(t, repo, "", 1000, "seed.md", "seed\n")
	resolved, err := filepath.EvalSymlinks(repo)
	require.NoError(t, err)
	return resolved
}

func TestALeadsCommitsAreTheOnesItsShellsTaggedNotTheBranchsHistory(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	before := commitAs(t, repo, shell.ReflogTag("lead-2"), 2000, "other.md", "another lead\n")
	own := commitAs(t, repo, leadTag, 3000, "mine.md", "a\nb\n")
	commitAs(t, repo, shell.ReflogTag("lead-10"), 3000, "same-second.md", "a lead whose ID starts the same\n")
	commitAs(t, repo, "", 4000, "later.md", "Brodie\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Len(t, got, 1)
	c := got[0]
	require.Equal(t, "master", c.Branch)
	require.Equal(t, []api.LeadCommit{{SHA: own, Subject: "write mine.md", CommittedAt: 3000_000}}, c.Commits)
	require.Equal(t, before, c.CommitsBase, "Revu diffs from the commit before the lead's first")
	require.Equal(t, own, c.CommitsHead)
	require.Equal(t, []api.ChangedFile{{Path: "mine.md", Added: 2}}, c.Files, "only the lead's own commits' files")
}

func TestAWorktreeWithNothingOfTheLeadsIsNoChange(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	commitAs(t, repo, shell.ReflogTag("lead-2"), 2000, "other.md", "another lead\n")

	require.Empty(t, changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag))
}

func TestMovingHEADToAnOlderCommitIsNoCommitOfTheLeads(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	gitAs(t, repo, "", 2000, "checkout", "-q", "-b", "side")
	commitAs(t, repo, "", 2000, "side.md", "s\n")
	gitAs(t, repo, leadTag, 3000, "checkout", "-q", "master")
	gitAs(t, repo, leadTag, 3000, "merge", "-q", "--ff-only", "side")

	require.Empty(t, changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag),
		"a checkout and a fast-forward make no commit")
}

func TestACommitRewrittenAwayIsNoLongerTheLeads(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "mine.md"), []byte("a\nb\n"), 0o644))
	gitAs(t, repo, leadTag, 3001, "commit", "-q", "-a", "--amend", "-m", "write mine.md again")
	amended := gitAs(t, repo, "", 3001, "rev-parse", "HEAD")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Len(t, got, 1)
	require.Len(t, got[0].Commits, 1)
	require.Equal(t, amended, got[0].Commits[0].SHA)
	require.Equal(t, gitAs(t, repo, "", 3001, "rev-parse", "HEAD~1"), got[0].CommitsBase)
}

func TestRebasedCommitsAreTheLeadsUnderTheirNewHashes(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	commitAs(t, clone, leadTag, 3000, "b.go", "package a\n")
	gitAs(t, clone, "", 3100, "checkout", "-q", "main")
	commitAs(t, clone, "", 3100, "c.go", "package a\n")
	gitAs(t, clone, leadTag, 3200, "checkout", "-q", "feat/x")
	gitAs(t, clone, leadTag, 3200, "rebase", "-q", "main")
	rebased := gitAs(t, clone, "", 3200, "rev-parse", "HEAD")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag)

	require.Len(t, got, 1)
	require.Len(t, got[0].Commits, 1, "main's commit isn't the lead's")
	require.Equal(t, rebased, got[0].Commits[0].SHA)
}

func TestAFeatureBranchLeadKeepsItsBranchAndSeesWhichCommitsArePushed(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	pushed := commitAs(t, clone, leadTag, 3000, "a.go", "package a\n\nfunc A() {}\n")
	gitIn(t, clone, "push", "-q", "origin", "feat/x")
	local := commitAs(t, clone, leadTag, 3100, "b.go", "package a\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag)

	require.Len(t, got, 1)
	c := got[0]
	require.Equal(t, "feat/x", c.Branch)
	require.Equal(t, "main", c.Base)
	require.Equal(t, []string{pushed, local}, []string{c.Commits[0].SHA, c.Commits[1].SHA})
	require.True(t, c.Commits[0].Pushed)
	require.False(t, c.Commits[1].Pushed)
}

func TestCommitsInAWorktreeTheLeadNeverNamedAreFoundThroughItsRepo(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	linked := filepath.Join(t.TempDir(), "linked")
	gitIn(t, clone, "worktree", "add", "-q", "-b", "feat/linked", linked)
	own := commitAs(t, linked, leadTag, 3000, "l.go", "package l\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag)

	require.Len(t, got, 1, "the lead ran in the root checkout and reached the worktree by cd \"$(wtp cd feat/linked)\"")
	require.Equal(t, "feat/linked", got[0].Branch)
	require.Equal(t, own, got[0].Commits[0].SHA)
}

func TestUncommittedLinesOfTheLeadsFilesAddToItsCommittedOnes(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "mine.md"), []byte("a\nb\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "theirs.md"), []byte("x\n"), 0o644))

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), []string{filepath.Join(repo, "mine.md")}, nil, leadTag)

	require.Equal(t, []api.ChangedFile{{Path: "mine.md", Added: 2}}, got[0].Files, "one line committed, one not; theirs.md isn't the lead's")
}

func TestARebaseOntoSomeoneElsesFreshCommitClaimsOnlyThePicks(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	commitAs(t, clone, leadTag, 3000, "b.go", "package a\n")
	gitAs(t, clone, "", 3000, "checkout", "-q", "main")
	theirs := commitAs(t, clone, shell.ReflogTag("lead-2"), 3000, "c.go", "package a\n")
	gitAs(t, clone, "", 3000, "checkout", "-q", "feat/x")
	gitAs(t, clone, leadTag, 3001, "rebase", "-q", "main")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag)

	require.Len(t, got[0].Commits, 1, "the rebase's start checks out lead-2's commit, made a second before")
	require.Equal(t, theirs, got[0].CommitsBase)
}

func TestCommitsOnABranchSwitchedAwayFromAreStillTheLeads(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	gitAs(t, repo, "", 2000, "checkout", "-q", "-b", "docs")
	own := commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	gitAs(t, repo, "", 3500, "checkout", "-q", "master")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Len(t, got, 1, "another lead switched the shared checkout back to master")
	require.Equal(t, own, got[0].Commits[0].SHA)
}

func TestARebaseOrFastForwardOntoSomeoneElsesFreshCommitIsNoCommitOfTheLeads(t *testing.T) {
	t.Parallel()
	tests := map[string][]string{
		"a rebase with nothing to pick": {"rebase", "-q", "main"},
		"a fast-forward by one commit":  {"merge", "-q", "--ff-only", "main"},
	}
	for name, command := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clone := clonedRepo(t)
			gitAs(t, clone, "", 3000, "checkout", "-q", "main")
			commitAs(t, clone, "", 3000, "c.go", "package a\n")
			gitAs(t, clone, "", 3000, "checkout", "-q", "feat/x")
			forgetReflogs(t, clone)
			gitAs(t, clone, leadTag, 3001, command...)

			require.Empty(t, changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag))
		})
	}
}

func TestAnEntrysTagIsReadOnlyFromWhereGitPutsIt(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		action string
		want   string
	}{
		"a commit":               {action: "commit anvil[lead-1]", want: leadTag},
		"a rebase pick":          {action: "rebase anvil[lead-1] (pick)", want: leadTag},
		"another lead's":         {action: "commit anvil[lead-10]", want: shell.ReflogTag("lead-10")},
		"an untagged commit":     {action: "commit"},
		"an untagged amend":      {action: "commit (amend)"},
		"text after the tag":     {action: "commit anvil[lead-1]x"},
		"no closing bracket":     {action: "commit anvil[lead-1"},
		"a tag not after a verb": {action: "anvil[lead-1]"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, entryTag(tc.action))
		})
	}
}

func TestALeadsCommitsStayItsOwnWhenSomeoneElseRebasesThem(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"Brodie in his terminal": "",
		"another lead":           shell.ReflogTag("lead-2"),
	}
	for name, rebaser := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clone := clonedRepo(t)
			commitAs(t, clone, leadTag, 3000, "b.go", "package a\n")
			gitAs(t, clone, "", 3100, "checkout", "-q", "main")
			commitAs(t, clone, "", 3100, "c.go", "package a\n")
			gitAs(t, clone, "", 3200, "checkout", "-q", "feat/x")
			gitAs(t, clone, rebaser, 3200, "rebase", "-q", "main")
			rebased := gitAs(t, clone, "", 3200, "rev-parse", "HEAD")

			mine := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag)
			theirs := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, shell.ReflogTag("lead-2"))

			require.Len(t, mine, 1)
			require.Equal(t, []string{rebased}, shas(mine[0].Commits))
			require.Empty(t, theirs, "rebasing someone's commit doesn't make it yours")
		})
	}
}

func TestAFileEditedInSeveralOfTheLeadsCommitsCountsItsNetLines(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	commitAs(t, repo, leadTag, 3000, "mine.md", "a\nb\n")
	commitAs(t, repo, leadTag, 3001, "mine.md", "a\nc\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Equal(t, []api.ChangedFile{{Path: "mine.md", Added: 2}}, got[0].Files)
}

func shas(commits []api.LeadCommit) []string {
	var out []string
	for _, c := range commits {
		out = append(out, c.SHA)
	}
	return out
}

func TestCommitsOnTwoBranchesHaveNoRangeAndCountEachCommit(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	gitAs(t, repo, "", 2000, "checkout", "-q", "-b", "docs")
	commitAs(t, repo, leadTag, 3000, "docs.md", "d\n")
	gitAs(t, repo, "", 3100, "checkout", "-q", "master")
	commitAs(t, repo, shell.ReflogTag("lead-2"), 3100, "theirs.md", "t\n")
	commitAs(t, repo, leadTag, 3200, "mine.md", "m\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Len(t, got, 1)
	require.Len(t, got[0].Commits, 2)
	require.Empty(t, got[0].CommitsBase, "no one range holds both commits")
	require.Empty(t, got[0].CommitsHead)
	require.Equal(t, []api.ChangedFile{{Path: "docs.md", Added: 1}, {Path: "mine.md", Added: 1}}, got[0].Files, "theirs.md isn't the lead's")
}

func TestARebaseInAnotherWorktreeOfTheRepoDoesntTakeTheLeadsCommits(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	commitAs(t, clone, leadTag, 3000, "b.go", "package a\n")
	gitAs(t, clone, "", 3050, "checkout", "-q", "main")
	commitAs(t, clone, "", 3050, "c.go", "package a\n")
	linked := filepath.Join(t.TempDir(), "linked")
	gitIn(t, clone, "worktree", "add", "-q", linked, "feat/x")
	gitAs(t, linked, shell.ReflogTag("lead-2"), 3100, "rebase", "-q", "main")
	rebased := gitAs(t, linked, "", 3100, "rev-parse", "HEAD")

	mine := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag)
	theirs := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, shell.ReflogTag("lead-2"))

	require.Len(t, mine, 1)
	require.Equal(t, []string{rebased}, shas(mine[0].Commits))
	require.Empty(t, theirs)
}

func TestALeadsFirstCommitInANewRepoIsItsOwn(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	gitAs(t, repo, "", 1000, "init", "-q", "-b", "master")
	first := commitAs(t, repo, leadTag, 3000, "notes.md", "a\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, []string{first}, shas(got[0].Commits))
	require.Empty(t, got[0].CommitsBase, "a root commit has no parent to diff from")
	require.Equal(t, []api.ChangedFile{{Path: "notes.md", Added: 1}}, got[0].Files)
}

func TestRebasingAColleaguesFetchedCommitsDoesntMakeThemTheLeads(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	cmd := exec.CommandContext(t.Context(), "git", "commit", "-q", "--allow-empty", "-m", "a colleague's fix")
	cmd.Dir = clone
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=c", "GIT_AUTHOR_EMAIL=colleague@x", "GIT_COMMITTER_NAME=c", "GIT_COMMITTER_EMAIL=colleague@x",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_DATE=@2000 +0000", "GIT_COMMITTER_DATE=@2000 +0000", "GIT_REFLOG_ACTION=commit untracked")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	gitIn(t, clone, "reflog", "expire", "--expire=all", "--all")
	own := commitAs(t, clone, leadTag, 3000, "b.go", "package a\n")
	gitAs(t, clone, "", 3100, "checkout", "-q", "main")
	commitAs(t, clone, "", 3100, "c.go", "package a\n")
	gitAs(t, clone, "", 3200, "checkout", "-q", "feat/x")
	gitAs(t, clone, leadTag, 3200, "rebase", "-q", "main")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag)

	require.Len(t, got, 1)
	require.Len(t, got[0].Commits, 1, "the colleague's commit was made elsewhere, so its pick isn't the lead's")
	require.NotEqual(t, own, got[0].Commits[0].SHA, "the lead's commit is the rebased copy")
	require.Equal(t, "write b.go", got[0].Commits[0].Subject)
}

func TestALeadsMergeOfMainSendsNoRange(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	commitAs(t, clone, leadTag, 3000, "b.go", "package a\n")
	gitAs(t, clone, "", 3100, "checkout", "-q", "main")
	commitAs(t, clone, "", 3100, "c.go", "package a\n")
	gitAs(t, clone, "", 3200, "checkout", "-q", "feat/x")
	gitAs(t, clone, leadTag, 3200, "merge", "-q", "--no-edit", "main")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone}, leadTag)

	require.Len(t, got[0].Commits, 2)
	require.Empty(t, got[0].CommitsBase, "the range would hold main's work")
	require.Equal(t, []api.ChangedFile{{Path: "b.go", Added: 1}}, got[0].Files, "a merge counts nothing main brought in")
}

func TestASubjectThatLooksLikeARebaseStepIsStillACommit(t *testing.T) {
	t.Parallel()
	for name, subject := range map[string]string{
		"a start step":   "note (start): the plan",
		"a fast-forward": "explain: Fast-forward",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := notesRepo(t)
			require.NoError(t, os.WriteFile(filepath.Join(repo, "n.md"), []byte("n\n"), 0o644))
			gitAs(t, repo, leadTag, 3000, "add", "n.md")
			gitAs(t, repo, leadTag, 3000, "commit", "-q", "-m", subject)

			got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

			require.Len(t, got, 1)
		})
	}
}

func TestAnUntrackedFileRecreatedAfterTheLeadDeletedItAddsToItsCount(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	gitAs(t, repo, leadTag, 3000, "rm", "-q", "seed.md")
	gitAs(t, repo, leadTag, 3000, "commit", "-q", "-m", "drop seed")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "seed.md"), []byte("a\nb\n"), 0o644))

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), []string{filepath.Join(repo, "seed.md")}, []string{repo}, leadTag)

	require.Equal(t, []api.ChangedFile{{Path: "seed.md", Added: 2, Deleted: 1}}, got[0].Files)
}

func TestAReflogThatIsntARegularFileIsAnErrorNotARead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a symlink to /dev/zero")
	}
	t.Parallel()
	repo := notesRepo(t)
	commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	reflog := filepath.Join(repo, ".git", "logs", "HEAD")
	require.NoError(t, os.Remove(reflog))
	require.NoError(t, os.Symlink("/dev/zero", reflog))

	_, err := changeReader{git: runGit, gh: noPR}.commitsIn(t.Context(), repo, leadTag, repoLogs{})

	require.ErrorContains(t, err, "is not a regular file")
}

func TestBareReposSharingADirectoryKeepTheirOwnReflogs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var worktrees []string
	for _, name := range []string{"a", "b"} {
		bare := filepath.Join(root, name+".git")
		gitIn(t, root, "init", "-q", "--bare", "-b", "main", bare)
		seed := filepath.Join(t.TempDir(), "seed")
		gitIn(t, root, "clone", "-q", bare, seed)
		gitIn(t, seed, "commit", "-q", "--allow-empty", "-m", "seed")
		gitIn(t, seed, "push", "-q", "origin", "HEAD:main")
		wt := filepath.Join(t.TempDir(), name)
		gitIn(t, bare, "worktree", "add", "-q", "-b", "feat/"+name, wt)
		commitAs(t, wt, leadTag, 3000, name+".md", "x\n")
		resolved, err := filepath.EvalSymlinks(wt)
		require.NoError(t, err)
		worktrees = append(worktrees, resolved)
	}

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, worktrees, leadTag)

	require.Len(t, got, 2)
}

// forgetReflogs empties a repo's reflogs, as if its commits so far had been
// fetched rather than made here.
func forgetReflogs(t *testing.T, repo string) {
	t.Helper()
	gitIn(t, repo, "reflog", "expire", "--expire=all", "--all")
}

func TestATaggedMoveOntoAFetchedCommitClaimsItOnlyWhenItLooksJustMade(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		movedAt int64
		toHEAD  bool
		claimed bool
	}{
		"a minute after it was made":       {movedAt: 3060, claimed: true},
		"just over a minute after":         {movedAt: 3061},
		"before it was made":               {movedAt: 2990},
		"onto the commit HEAD already has": {movedAt: 3005, toHEAD: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := notesRepo(t)
			child := commitAs(t, repo, "", 3000, "child.md", "c\n")
			if !tc.toHEAD {
				gitAs(t, repo, "", 3000, "reset", "-q", "--hard", "HEAD~1")
			}
			forgetReflogs(t, repo)
			gitAs(t, repo, leadTag, tc.movedAt, "reset", "-q", "--hard", child)

			got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

			if tc.claimed {
				require.Len(t, got, 1)
				require.Equal(t, []string{child}, shas(got[0].Commits))
				return
			}
			require.Empty(t, got)
		})
	}
}

func TestALeadsCommitsOnUnrelatedHistoriesAreAllFound(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	own := commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	gitAs(t, repo, "", 3100, "checkout", "-q", "--orphan", "other")
	gitAs(t, repo, "", 3100, "rm", "-q", "-r", "--cached", ".")
	orphan := commitAs(t, repo, leadTag, 3200, "other.md", "o\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Len(t, got, 1)
	require.ElementsMatch(t, []string{own, orphan}, shas(got[0].Commits))
}

func TestReflogLinesGitCouldntHaveWrittenAreSkipped(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	own := commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	parent := gitAs(t, repo, "", 3000, "rev-parse", "HEAD~1")
	lines := []string{
		"no tab at all",
		parent + " " + own + " <t@t> 3000\tcommit anvil[lead-1]: too few fields",
		parent + " " + own + " t <t@t> soon +0000\tcommit anvil[lead-1]: a bad time",
		parent + " " + own + " 3000 +0000\tcommit anvil[lead-1]: no committer",
		parent + " nothash t <t@t> 3000 +0000\tcommit anvil[lead-1]: a bad new commit",
		"nothash " + own + " t <t@t> 3000 +0000\tcommit anvil[lead-1]: a bad old commit",
		parent + " " + own + " <t@t> 3000 +0000\tcommit anvil[lead-1]: write mine.md",
	}
	reflog := filepath.Join(repo, ".git", "logs", "HEAD")
	require.NoError(t, os.WriteFile(reflog, []byte(strings.Join(lines, "\n")+"\n"), 0o644))

	entries, err := changeReader{git: runGit, gh: noPR}.reflog(t.Context(), repo)

	require.NoError(t, err)
	require.Equal(t, []reflogEntry{{worktree: repo, old: parent, new: own, at: 3000, committerEmail: "t@t", tag: leadTag}}, entries,
		"a committer with no name still leaves five fields")
}

func TestOnlyALongReflogsTailIsRead(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	own := commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	reflog := filepath.Join(repo, ".git", "logs", "HEAD")
	raw, err := os.ReadFile(reflog)
	require.NoError(t, err)
	padding := strings.Repeat("an old line far beyond the read limit\n", reflogReadLimit/36+1)
	require.NoError(t, os.WriteFile(reflog, append([]byte(padding), raw...), 0o644))

	got, err := changeReader{git: runGit, gh: noPR}.commitsIn(t.Context(), repo, leadTag, repoLogs{})

	require.NoError(t, err)
	require.Equal(t, []string{own}, shas(got.list))
}

func TestReadCommitsSkipsLinesItCantRead(t *testing.T) {
	t.Parallel()
	git := func(context.Context, string, ...string) (string, error) {
		return "garbage\nsha1\x1fp\x1fsoon\x1fe\x1fd\x1fbad time\nsha2\x1fp\x1f3000\x1fe\x1f3000\x1fgood", nil
	}

	got, err := changeReader{git: git}.readCommits(t.Context(), t.TempDir(), []string{"sha1", "sha2"})

	require.NoError(t, err)
	require.Equal(t, map[string]commitInfo{"sha2": {parents: []string{"p"}, committed: 3000, authorEmail: "e", authorDate: "3000", subject: "good"}}, got)
}

func TestEveryRepoAShellReachedIsLookedIn(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	linked := filepath.Join(t.TempDir(), "linked")
	gitIn(t, clone, "worktree", "add", "-q", "-b", "feat/linked", linked)
	notes := notesRepo(t)
	own := commitAs(t, notes, leadTag, 3000, "mine.md", "a\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{clone, linked, notes}, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, []string{own}, shas(got[0].Commits))
}

func TestALeadWithNoCommitsCountsOnlyTheFilesItWrote(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "new.md"), []byte("n\n"), 0o644))

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), []string{filepath.Join(repo, "new.md")}, nil, leadTag)

	require.Equal(t, []api.ChangedFile{{Path: "new.md", Added: 1}}, got[0].Files, "HEAD's commit isn't the lead's")
}

func TestAReflogFieldThatIsntAHashNeverReachesGit(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	own := commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("keep\n"), 0o644))
	reflog := filepath.Join(repo, ".git", "logs", "HEAD")
	f, err := os.OpenFile(reflog, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("--output=" + victim + " " + own + " t <t@t> 3000 +0000\tcommit anvil[lead-1]: x\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	got, err := changeReader{git: runGit, gh: noPR}.commitsIn(t.Context(), repo, leadTag, repoLogs{})

	require.NoError(t, err)
	require.Equal(t, []string{own}, shas(got.list))
	content, err := os.ReadFile(victim)
	require.NoError(t, err)
	require.Equal(t, "keep\n", string(content))
}

func TestAMailmapDoesntHideTheLeadsCommits(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".mailmap"), []byte("T <canonical@x> <t@t>\n"), 0o644))
	own := commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, []string{own}, shas(got[0].Commits))
}

func TestACommitsOnlyLeadCountsNoneOfTheWorktreesOtherEdits(t *testing.T) {
	t.Parallel()
	repo := notesRepo(t)
	commitAs(t, repo, leadTag, 3000, "mine.md", "a\n")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "seed.md"), []byte("someone else\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "theirs.md"), []byte("t\n"), 0o644))

	got := changeReader{git: runGit, gh: noPR}.changes(t.Context(), nil, []string{repo}, leadTag)

	require.Equal(t, []api.ChangedFile{{Path: "mine.md", Added: 1}}, got[0].Files)
}

func TestReachedWalksBackOnlyToTheCommitsCommonAncestor(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		mergeBase error
		want      []string
	}{
		"related commits":   {want: []string{"rev-list", "HEAD", "--branches", "--not", "base^@"}},
		"unrelated commits": {mergeBase: errors.New("no common ancestor"), want: []string{"rev-list", "HEAD", "--branches"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var revList []string
			git := func(_ context.Context, _ string, args ...string) (string, error) {
				if args[0] == "merge-base" {
					return "base", tc.mergeBase
				}
				revList = args
				return "a", nil
			}

			got, err := changeReader{git: git}.reachedOf(t.Context(), "/repo", []string{"a", "b"})

			require.NoError(t, err)
			require.Equal(t, map[string]bool{"a": true}, got)
			require.Equal(t, tc.want, revList)
		})
	}
}

func TestABrokenSiblingWorktreeFailsOnlyReadsOfItself(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	own := commitAs(t, clone, leadTag, 3000, "b.go", "package a\n")
	linked := filepath.Join(t.TempDir(), "linked")
	gitIn(t, clone, "worktree", "add", "-q", "-b", "feat/linked", linked)
	require.NoError(t, os.Remove(filepath.Join(linked, ".git")))
	top, err := filepath.EvalSymlinks(clone)
	require.NoError(t, err)
	brokenTop, err := filepath.EvalSymlinks(linked)
	require.NoError(t, err)
	logs := repoLogs{}
	r := changeReader{git: runGit, gh: noPR}

	got, err := r.commitsIn(t.Context(), top, leadTag, logs)
	_, brokenErr := r.commitsIn(t.Context(), brokenTop, leadTag, logs)

	require.NoError(t, err)
	require.Equal(t, []string{own}, shas(got.list))
	require.ErrorContains(t, brokenErr, "find the reflog of")
}

func TestReadSaysWhichReposItCouldntRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a symlink to /dev/zero")
	}
	t.Parallel()
	repo := notesRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "new.md"), []byte("n\n"), 0o644))
	reflog := filepath.Join(repo, ".git", "logs", "HEAD")
	require.NoError(t, os.Remove(reflog))
	require.NoError(t, os.Symlink("/dev/zero", reflog))

	got, err := changeReader{git: runGit, gh: noPR}.read(t.Context(), []string{filepath.Join(repo, "new.md")}, nil, leadTag)

	require.ErrorContains(t, err, "is not a regular file")
	require.Len(t, got, 1, "the files it wrote still count")
}

func TestALeadThatOnlyPushedCommitsToAnExistingPRShowsThatPR(t *testing.T) {
	t.Parallel()
	clone := clonedRepo(t)
	commitAs(t, clone, leadTag, 3000, "fix.go", "package a\n")
	gitIn(t, clone, "push", "-q", "origin", "feat/x")
	var asked []string
	gh := func(_ context.Context, _ string, args ...string) (string, error) {
		asked = args
		return `{"number":409,"url":"https://github.com/o/r/pull/409","state":"OPEN","baseRefName":"main"}`, nil
	}

	got := changeReader{git: runGit, gh: gh}.changes(t.Context(), nil, []string{clone}, leadTag)

	require.Len(t, got, 1)
	require.Equal(t, []string{"pr", "view", "feat/x"}, asked[:3], "the PR is looked up by the branch the lead committed on")
	require.NotNil(t, got[0].PR)
	require.Equal(t, "https://github.com/o/r/pull/409", got[0].PR.URL)
	require.True(t, got[0].Commits[0].Pushed)
}
