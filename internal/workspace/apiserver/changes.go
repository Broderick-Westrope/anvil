package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/gitsafe"
)

const changeCommandTimeout = 10 * time.Second

type changeReader struct {
	git func(ctx context.Context, dir string, args ...string) (string, error)
	gh  func(ctx context.Context, dir string, args ...string) (string, error)
}

func newChangeReader() changeReader { return changeReader{git: runGit, gh: runGH} }

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return run(ctx, dir, "git", append(append(slices.Clone(gitsafe.Config), "--literal-pathspecs"), args...)...)
}

func runGH(ctx context.Context, dir string, args ...string) (string, error) {
	return run(ctx, dir, "gh", args...)
}

func run(ctx context.Context, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, changeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	// A grandchild still holding stdout would otherwise keep Output waiting
	// past ctx.
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitsafe.ReadEnv)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// read is best effort: a file, directory or reflog git couldn't read is
// left out, and the error joins why.
func (r changeReader) read(ctx context.Context, files, dirs []string, tag string) ([]api.LeadChange, error) {
	byWorktree, err := r.worktrees(ctx, files)
	reached := slices.Collect(maps.Keys(byWorktree))
	errs := []error{err}
	for _, dir := range dirs {
		top, err := r.toplevel(ctx, dir)
		errs = append(errs, err)
		if top != "" {
			reached = append(reached, top)
		}
	}
	worktrees, err := r.withSiblingWorktrees(ctx, reached)
	errs = append(errs, err)
	out := []api.LeadChange{}
	logs := repoLogs{}
	for _, top := range worktrees {
		paths := byWorktree[top]
		slices.Sort(paths)
		commits, err := r.commitsIn(ctx, top, tag, logs)
		errs = append(errs, err)
		if len(paths) == 0 && len(commits.list) == 0 {
			continue
		}
		c, err := r.change(ctx, top, paths, commits)
		errs = append(errs, err)
		out = append(out, c)
	}
	return out, errors.Join(errs...)
}

// withSiblingWorktrees adds every other worktree of each one's repo, sorted,
// since a lead may have reached a worktree by a path no tool call names.
// The error joins every repo whose worktrees git couldn't list.
func (r changeReader) withSiblingWorktrees(ctx context.Context, worktrees []string) ([]string, error) {
	all := map[string]bool{}
	repos := map[string]bool{}
	var errs []error
	for _, top := range worktrees {
		all[top] = true
		repo := r.commonDir(ctx, top)
		if repos[repo] {
			continue
		}
		repos[repo] = true
		linked, err := r.linkedWorktrees(ctx, top)
		errs = append(errs, err)
		for _, l := range linked {
			all[l] = true
		}
	}
	return slices.Sorted(maps.Keys(all)), errors.Join(errs...)
}

// commonDir is the git dir top's worktrees share, else top.
func (r changeReader) commonDir(ctx context.Context, top string) string {
	common, err := r.git(ctx, top, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return top
	}
	resolved, err := filepath.EvalSymlinks(common)
	if err != nil {
		return top
	}
	return resolved
}

// worktrees groups files by the git worktree each lies in, as paths
// relative to its toplevel, leaving out files in no repo. A file whose
// directory is gone counts only when its nearest existing ancestor's index
// or HEAD tracks it, so a removed subdirectory's files are deletions, staged
// or not, while a removed worktree's files aren't the repo's around it. The
// error joins every directory git couldn't place and every index or HEAD it
// couldn't list; the files there are left out too.
func (r changeReader) worktrees(ctx context.Context, files []string) (map[string][]string, error) {
	byWorktree := map[string][]string{}
	add := func(top, rel string) {
		if !slices.Contains(byWorktree[top], rel) {
			byWorktree[top] = append(byWorktree[top], rel)
		}
	}
	tops := map[string]string{}
	gone := map[string][]string{}
	var errs []error
	for _, f := range files {
		dir, dirGone := existingDir(f)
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
		if dirGone {
			gone[top] = append(gone[top], rel)
			continue
		}
		add(top, rel)
	}
	for _, top := range slices.Sorted(maps.Keys(gone)) {
		rels := gone[top]
		indexed, err := r.git(ctx, top, append([]string{"ls-files", "-z", "--"}, rels...)...)
		if err != nil {
			errs = append(errs, fmt.Errorf("list the tracked files of %s: %w", top, err))
			continue
		}
		committed, err := r.git(ctx, top, append([]string{"ls-tree", "-r", "-z", "--name-only", "HEAD", "--"}, rels...)...)
		if err != nil {
			if _, headErr := r.git(ctx, top, "rev-parse", "--verify", "--quiet", "HEAD"); headErr == nil {
				errs = append(errs, fmt.Errorf("list the committed files of %s: %w", top, err))
				continue
			}
		}
		tracked := slices.Concat(strings.Split(indexed, "\x00"), strings.Split(committed, "\x00"))
		for _, rel := range rels {
			if slices.Contains(tracked, filepath.ToSlash(rel)) {
				add(top, rel)
			}
		}
	}
	return byWorktree, errors.Join(errs...)
}

// existingDir is the nearest ancestor of path that exists, and whether
// path's own directory is gone.
func existingDir(path string) (string, bool) {
	dir := filepath.Dir(path)
	for gone := false; ; gone = true {
		if _, err := os.Stat(dir); err == nil {
			return dir, gone
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir, gone
		}
		dir = parent
	}
}

// toplevel returns the toplevel of the worktree dir lies in, "" when it
// lies in no repo or no longer exists, and an error when git couldn't
// tell.
func (r changeReader) toplevel(ctx context.Context, dir string) (string, error) {
	top, err := r.git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "not a git repository") {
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

// change reads top's change; the error joins every read git failed, after
// which the change may be short.
func (r changeReader) change(ctx context.Context, top string, paths []string, commits ownCommits) (api.LeadChange, error) {
	c := api.LeadChange{Worktree: top, Repo: top, Commits: commits.list, CommitsBase: commits.base, CommitsHead: commits.head}
	if common := r.commonDir(ctx, top); common != top {
		c.Repo = filepath.Dir(common)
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
	var errs []error
	if c.Base != "" {
		if mb, err := r.git(ctx, top, "merge-base", "HEAD", "origin/"+c.Base); err == nil {
			var aheadErr, unpushedErr error
			c.Ahead, aheadErr = countOf(r.git(ctx, top, "rev-list", "--count", mb+"..HEAD"))
			c.Unpushed, unpushedErr = countOf(r.git(ctx, top, "rev-list", "--count", "HEAD", "--not", "--remotes"))
			errs = append(errs, aheadErr, unpushedErr)
		}
	}
	status, err := r.git(ctx, top, "status", "--porcelain")
	errs = append(errs, err)
	if status != "" {
		c.Uncommitted = len(strings.Split(status, "\n"))
	}
	c.Files, err = r.files(ctx, top, paths, commits)
	errs = append(errs, err)
	return c, errors.Join(errs...)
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

func countOf(out string, err error) (*int, error) {
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return nil, fmt.Errorf("read a count: %w", err)
	}
	return &n, nil
}

// files counts the lines of top's changed files; the error joins every
// read git failed, leaving out what it would have counted. A diff against
// an unborn HEAD isn't a failure: there is nothing tracked to compare.
func (r changeReader) files(ctx context.Context, top string, paths []string, commits ownCommits) ([]api.ChangedFile, error) {
	counted := map[string]api.ChangedFile{}
	add := func(numstat string) {
		for line := range strings.SplitSeq(numstat, "\x00") {
			fields := strings.SplitN(strings.TrimLeft(line, "\n"), "\t", 3)
			if len(fields) != 3 {
				continue
			}
			added, _ := strconv.Atoi(fields[0])
			deleted, _ := strconv.Atoi(fields[1])
			f := counted[fields[2]]
			counted[fields[2]] = api.ChangedFile{Path: fields[2], Added: f.Added + added, Deleted: f.Deleted + deleted}
		}
	}
	var errs []error
	switch {
	case commits.onlyLeads:
		out, err := r.git(ctx, top, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--numstat", "-z", commits.base, commits.head)
		errs = append(errs, err)
		add(out)
	case len(commits.list) > 0:
		args := []string{"log", "--no-walk=unsorted", "--no-ext-diff", "--no-textconv", "--no-renames", "--numstat", "-z", "--format="}
		for _, c := range commits.list {
			args = append(args, c.SHA)
		}
		out, err := r.git(ctx, top, args...)
		errs = append(errs, err)
		add(out)
	}
	if len(paths) > 0 {
		args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--numstat", "-z", "HEAD", "--"}, paths...)
		out, err := r.git(ctx, top, args...)
		if err != nil {
			if _, headErr := r.git(ctx, top, "rev-parse", "--verify", "--quiet", "HEAD"); headErr == nil {
				errs = append(errs, err)
			}
		}
		add(out)
		untrackedArgs := append([]string{"ls-files", "-z", "--others", "--exclude-standard", "--"}, paths...)
		out, err = r.git(ctx, top, untrackedArgs...)
		errs = append(errs, err)
		if err == nil {
			for path := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
				lines, err := countLines(filepath.Join(top, path))
				if err != nil {
					continue
				}
				f := counted[path]
				counted[path] = api.ChangedFile{Path: path, Added: f.Added + lines, Deleted: f.Deleted}
			}
		}
	}
	out := []api.ChangedFile{}
	for _, f := range counted {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b api.ChangedFile) int { return strings.Compare(a.Path, b.Path) })
	return out, errors.Join(errs...)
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
	pr, err := r.viewPR(ctx, top, branch)
	if err != nil && noPullRequest(err) {
		return nil, nil
	}
	return pr, err
}

// viewPR reads the pull request selector names, a branch or a URL, with
// gh run in dir: nil when gh reads no number.
func (r changeReader) viewPR(ctx context.Context, dir, selector string) (*api.PullRequest, error) {
	out, err := r.gh(ctx, dir, "pr", "view", "--json", "number,url,state,isDraft,baseRefName,reviewDecision,statusCheckRollup", "--", selector)
	if err != nil {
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
