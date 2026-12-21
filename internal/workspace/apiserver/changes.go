package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

const changeCommandTimeout = 10 * time.Second

type changeReader struct {
	git func(ctx context.Context, dir string, args ...string) (string, error)
	gh  func(ctx context.Context, dir string, args ...string) (string, error)
}

func newChangeReader() changeReader { return changeReader{git: runGit, gh: runGH} }

// runGit runs git with the repo's command-running config switched off:
// the files it reads were written by an agent, and a lead's edit could set
// core.fsmonitor or an external diff to run in the chief's process.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return run(ctx, dir, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "diff.external="}, args...)...)
}

func runGH(ctx context.Context, dir string, args ...string) (string, error) {
	return run(ctx, dir, "gh", args...)
}

func run(ctx context.Context, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, changeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	// A lead may be running git in the same worktree; optional locks
	// would make its index.lock writes fail against ours.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// read is best effort: a file git couldn't place is left out.
func (r changeReader) read(ctx context.Context, files []string) []api.LeadChange {
	byWorktree, _ := r.worktrees(ctx, files)
	var worktrees []string
	for top := range byWorktree {
		worktrees = append(worktrees, top)
	}
	slices.Sort(worktrees)
	out := []api.LeadChange{}
	for _, top := range worktrees {
		paths := byWorktree[top]
		slices.Sort(paths)
		out = append(out, r.change(ctx, top, paths))
	}
	return out
}

// worktrees groups files by the git worktree each lies in, as paths
// relative to its toplevel, leaving out files in no repo. The error joins
// every directory git couldn't place; the files there are left out too.
func (r changeReader) worktrees(ctx context.Context, files []string) (map[string][]string, error) {
	byWorktree := map[string][]string{}
	tops := map[string]string{}
	var errs []error
	for _, f := range files {
		dir := existingDir(f)
		top, ok := tops[dir]
		if !ok {
			var err error
			top, err = r.toplevel(ctx, dir)
			if err != nil {
				errs = append(errs, err)
			}
			tops[dir] = top
		}
		if top == "" {
			continue
		}
		rel, err := filepath.Rel(top, resolvedPath(f))
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		if !slices.Contains(byWorktree[top], rel) {
			byWorktree[top] = append(byWorktree[top], rel)
		}
	}
	return byWorktree, errors.Join(errs...)
}

func existingDir(path string) string {
	dir := filepath.Dir(path)
	for {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

// toplevel returns the toplevel of the worktree dir lies in, "" when it
// lies in no repo, and an error when git couldn't tell.
func (r changeReader) toplevel(ctx context.Context, dir string) (string, error) {
	top, err := r.git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return "", nil
		}
		return "", fmt.Errorf("find the worktree of %s: %w", dir, err)
	}
	resolved, err := filepath.EvalSymlinks(top)
	if err != nil {
		return "", fmt.Errorf("find the worktree of %s: %w", dir, err)
	}
	return resolved, nil
}

func resolvedPath(path string) string {
	dir, rest := filepath.Dir(path), filepath.Base(path)
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

func (r changeReader) change(ctx context.Context, top string, paths []string) api.LeadChange {
	c := api.LeadChange{Worktree: top, Repo: top}
	if common, err := r.git(ctx, top, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		if resolved, err := filepath.EvalSymlinks(filepath.Dir(common)); err == nil {
			c.Repo = resolved
		}
	}
	c.Branch, _ = r.git(ctx, top, "symbolic-ref", "--short", "HEAD")
	remoteDefault, localDefault := r.defaultBranch(ctx, top)
	c.OnDefaultBranch = localDefault != "" && c.Branch == localDefault
	pr, err := r.pullRequest(ctx, top, c.Branch)
	c.PR = pr
	if err != nil {
		c.PRError = err.Error()
	}
	c.Base = remoteDefault
	if c.PR != nil && c.PR.Base != "" {
		c.Base = c.PR.Base
	}
	compare := "HEAD"
	if c.Base != "" {
		if mb, err := r.git(ctx, top, "merge-base", "HEAD", "origin/"+c.Base); err == nil {
			compare = mb
			c.Ahead = countOf(r.git(ctx, top, "rev-list", "--count", mb+"..HEAD"))
			c.Unpushed = countOf(r.git(ctx, top, "rev-list", "--count", "HEAD", "--not", "--remotes"))
		}
	}
	if status, err := r.git(ctx, top, "status", "--porcelain"); err == nil && status != "" {
		c.Uncommitted = len(strings.Split(status, "\n"))
	}
	c.Files = r.files(ctx, top, compare, paths)
	return c
}

func (r changeReader) defaultBranch(ctx context.Context, top string) (remote, local string) {
	if head, err := r.git(ctx, top, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		remote = strings.TrimPrefix(head, "origin/")
		return remote, remote
	}
	candidates := []string{"main", "master"}
	if configured, err := r.git(ctx, top, "config", "init.defaultBranch"); err == nil {
		candidates = append([]string{configured}, candidates...)
	}
	for _, b := range candidates {
		if _, err := r.git(ctx, top, "rev-parse", "--verify", "--quiet", "refs/heads/"+b); err == nil {
			return "", b
		}
	}
	return "", ""
}

// routeKey reads what review routing needs of worktree, without gh: its
// branch ("" when detached) and whether that's the default branch. A git
// failure is an error, never "no branch", so routing can't guess.
func (r changeReader) routeKey(ctx context.Context, worktree string) (branch string, onDefault bool, err error) {
	head, err := r.git(ctx, worktree, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		// symbolic-ref fails on a detached HEAD too; only a worktree git
		// can still read is detached rather than unreadable.
		if _, repoErr := r.git(ctx, worktree, "rev-parse", "--git-dir"); repoErr != nil {
			return "", false, fmt.Errorf("read the branch of %s: %w", worktree, repoErr)
		}
		return "", false, nil
	}
	_, localDefault := r.defaultBranch(ctx, worktree)
	return head, head == localDefault, nil
}

func countOf(out string, err error) *int {
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return nil
	}
	return &n
}

func (r changeReader) files(ctx context.Context, top, compare string, paths []string) []api.ChangedFile {
	counted := map[string]api.ChangedFile{}
	args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--numstat", "-z", compare, "--"}, paths...)
	if out, err := r.git(ctx, top, args...); err == nil {
		for line := range strings.SplitSeq(out, "\x00") {
			fields := strings.SplitN(line, "\t", 3)
			if len(fields) != 3 {
				continue
			}
			added, _ := strconv.Atoi(fields[0])
			deleted, _ := strconv.Atoi(fields[1])
			counted[fields[2]] = api.ChangedFile{Path: fields[2], Added: added, Deleted: deleted}
		}
	}
	untrackedArgs := append([]string{"ls-files", "-z", "--others", "--exclude-standard", "--"}, paths...)
	if out, err := r.git(ctx, top, untrackedArgs...); err == nil {
		for path := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
			lines, err := countLines(filepath.Join(top, path))
			if err != nil {
				continue
			}
			counted[path] = api.ChangedFile{Path: path, Added: lines}
		}
	}
	out := []api.ChangedFile{}
	for _, f := range counted {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b api.ChangedFile) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// noPullRequest reports whether gh's err says the branch has no pull
// request to find, rather than that gh couldn't look.
func noPullRequest(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "no pull requests found") ||
		strings.Contains(msg, "no git remotes found") ||
		strings.Contains(msg, "point to a known GitHub host")
}

var failedChecks = map[string]bool{
	"FAILURE": true, "CANCELLED": true, "TIMED_OUT": true, "ACTION_REQUIRED": true, "STARTUP_FAILURE": true,
}

// pullRequest reads branch's pull request with gh: nil with no error when
// it has none, and an error when gh couldn't tell.
func (r changeReader) pullRequest(ctx context.Context, top, branch string) (*api.PullRequest, error) {
	if branch == "" {
		return nil, nil
	}
	if remotes, err := r.git(ctx, top, "remote"); err == nil && remotes == "" {
		return nil, nil
	}
	out, err := r.gh(ctx, top, "pr", "view", branch, "--json", "number,url,state,isDraft,baseRefName,reviewDecision,statusCheckRollup")
	if err != nil {
		if noPullRequest(err) {
			return nil, nil
		}
		return nil, err
	}
	var pr struct {
		Number      int    `json:"number"`
		URL         string `json:"url"`
		State       string `json:"state"`
		IsDraft     bool   `json:"isDraft"`
		BaseRefName string `json:"baseRefName"`
		Decision    string `json:"reviewDecision"`
		// Checks mixes check runs (status, conclusion) and commit
		// statuses (state).
		Checks []struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			State      string `json:"state"`
		} `json:"statusCheckRollup"`
	}
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return nil, fmt.Errorf("read gh pr view: %w", err)
	}
	if pr.Number == 0 {
		return nil, nil
	}
	checks := ""
	for _, c := range pr.Checks {
		switch {
		case failedChecks[c.Conclusion], c.State == "FAILURE" || c.State == "ERROR":
			checks = "failure"
		case checks == "failure":
		case c.Status != "" && c.Status != "COMPLETED", c.State == "PENDING" || c.State == "EXPECTED":
			checks = "pending"
		case checks == "":
			checks = "success"
		}
	}
	return &api.PullRequest{
		Number: pr.Number, URL: pr.URL, State: strings.ToLower(pr.State), Draft: pr.IsDraft, Base: pr.BaseRefName, Checks: checks,
		ReviewDecision: strings.ToLower(pr.Decision),
	}, nil
}

// untrackedReadLimit caps how much of one untracked file is read to count
// its lines; a lead may have written anything there.
const untrackedReadLimit = 8 << 20

// countLines counts the newlines in a regular file's first
// untrackedReadLimit bytes. Anything else (a symlink to /dev/zero, a
// FIFO) is an error, so the chief never reads it.
func countLines(path string) (int, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, untrackedReadLimit))
	if err != nil {
		return 0, err
	}
	return bytes.Count(raw, []byte("\n")), nil
}
