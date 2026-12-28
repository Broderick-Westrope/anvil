---
name: finishing-a-development-branch
description: "Lands or wraps up work on a feature branch in a linked worktree: verifies tests, then merges locally, opens a PR, lands a PR (CI green, merge, install, clean up), keeps the branch, or discards it. Use when implementation is done and the user wants to merge, open a PR or a stack of PRs, land work, or clean up a branch or worktree."
---

# Finishing a Development Branch

Worktree commands follow the **using-git-worktrees** skill. Load it if you haven't.

## 1. Verify

Run the project's full test suite and linters in the worktree. If anything fails, fix it before going further. Don't offer to merge or open a PR for failing work.

## 2. Find the Base Branch

Use the branch the user named. Otherwise use the branch checked out in the root worktree, which is normally the default branch:

```bash
git -C "$(wtp cd @)" branch --show-current
```

## 3. Pick an Option

If the branch is a stack layer (see `anvil://skills/using-git-worktrees/stacks.md`), follow [Stacks](#stacks) instead of the options below.

If the user already said what they want, do that. Otherwise ask once, with exactly these options:

```
Work on <branch> is complete. What would you like to do?

1. Merge into <base> locally
2. Push and open a pull request
3. Land it: open a pull request, get CI green, merge, install and clean up
4. Keep the branch as-is
5. Discard this work
```

Choosing option 1, 2, 3 or 5 is the user's explicit permission to commit to the base branch, push, merge, or delete work, as that option describes. Nothing else is. "Make PRs, get green, merge, install, cleanup" and "land it" mean option 3, for every branch the work produced.

## 4. Do It

`$path` is the feature worktree (`wtp cd <branch>`). `$root` is the root worktree (`wtp cd @`).

### Option 1: Merge Locally

Keep history linear: rebase the branch onto the latest base, then fast-forward the base in the root worktree.

```bash
git -C "$root" pull --ff-only
git -C "$path" rebase <base>
<run the test suite in $path again>
git -C "$root" merge --ff-only <branch>
cd "$root" && wtp remove <branch>
```

If the rebase conflicts, resolve the conflicts in `$path` and continue. If the root worktree has uncommitted changes or isn't on `<base>`, stop and tell the user instead of touching it.

### Option 2: Push and Open a PR

```bash
git -C "$path" push -u origin <branch>
cd "$path" && gh pr create --title "<title>" --body "<body>"
```

Write the title and body as described in `<pull_requests>`, which defers to the repository's PR conventions. Keep the worktree: the PR may need more commits.

### Option 3: Land It

The user chose this up front, so a failing check is yours to fix and push again without asking, unless the fix would change what the PR does or needs a decision from them.

1. Push and open the PR as in Option 2, and start a CI watcher as described in `<ci_checks>`.
2. When a check fails, read only the failing log, fix the cause in `$path`, run the same check locally, commit, push, and watch again. Repeat until every check passes.
3. Merge with the method the repository allows (`gh repo view --json squashMergeAllowed,mergeCommitAllowed,rebaseMergeAllowed`), for example `gh pr merge <number> --repo <owner>/<repo> --squash`, run as a command of its own: naming the repository lets permission rules and hooks tell whose it is. If the merge is blocked only by required reviews (`gh pr view <number> --json reviewDecision,mergeStateStatus` shows `reviewDecision` `REVIEW_REQUIRED` and `mergeStateStatus` `BLOCKED` with every check passing), stop here: report the PR as green and waiting for review, and keep the worktree. Never bypass a required review with `--admin`.
4. With several branches, land them one at a time. After each merge, rebase the next onto the new base, rerun its tests and linters locally, `git push --force-with-lease`, and watch its CI again, since the base it was checked against has changed. If a permission rule blocks the force-push, stop landing there and hand the user the exact command.
5. Fast-forward the root worktree: `git -C "$root" pull --ff-only`.
6. Install: run the install step the repository's memory file names. If it names none, skip this and say so.
7. Clean up: `cd "$root" && wtp remove <branch>`, then `git push origin --delete <branch>` unless GitHub already deleted it (if a permission rule blocks it, leave the remote branch and say so). If `wtp remove` refuses because a squash-merged branch looks unmerged, check `gh pr view <number> --json state` says `MERGED` before using `--force-branch`.

Report each merged PR's URL, what was installed, and every fix pushed to get CI green.

### Option 4: Keep As-Is

Report the branch name and worktree path. Change nothing.

### Option 5: Discard

Confirm first, listing exactly what will be lost:

```
This permanently deletes:
- Branch <branch> and its commits: <git log --oneline <base>..<branch>>
- Worktree at <path>, including uncommitted changes

Type 'discard' to confirm.
```

Only after the user types `discard`:

```bash
cd "$root" && wtp remove --force --force-branch <branch>
```

## Stacks

A stack exists so each layer is reviewed as its own PR, so it lands on GitHub, never through a local merge. Run step 1 on every layer, bottom first, each in its own worktree (`wtp cd <layer>`, or `wtp add <layer> --stay` if it has none), since each one merges on its own. If the user already said what they want, do that. Otherwise ask once:

```
The stack <bottom> ... <top> is complete. What would you like to do?

1. Push and open a pull request for each layer
2. Keep the stack as-is
```

Choosing option 1 is the user's explicit permission to push every layer.

### Option 1: Push and Open PRs

```bash
cd "$path" && gh stack submit --auto
cd "$path" && gh stack view --json     # each layer's PR number and URL
```

`submit` pushes every layer and opens draft PRs with generated titles and bodies. Write each layer's title and body as described in `<pull_requests>`, from that layer's own commits (`git log <branch below>..<layer>`, where the bottom layer's branch below is the trunk), and set them with `gh pr edit <number> --repo <owner>/<repo> --title ... --body-file /tmp/<file>`, one command per PR. Start a CI watcher for each PR as described in `<ci_checks>`, and report every PR URL. Keep the worktrees.

If `submit` exits 9, stacked PRs aren't enabled on the repository: tell the user and stop.

Merging comes later, once the PRs are approved and the user asks for it: `gh stack merge <pr> --yes` merges that PR and every unmerged one below it. `gh pr merge` can't merge a stacked PR.

### Option 2: Keep As-Is

Report the layers and each layer's worktree path. Change nothing.

## Quick Reference

| Option | Base branch | Pushes | Worktree | Branch |
|---|---|---|---|---|
| 1. Merge locally | Fast-forwarded | No | Removed | Deleted |
| 2. Open PR | Unchanged | Yes | Kept | Kept |
| 3. Land | Merged on GitHub, root fast-forwarded | Yes | Removed | Deleted |
| 4. Keep | Unchanged | No | Kept | Kept |
| 5. Discard | Unchanged | No | Removed | Deleted (forced) |
