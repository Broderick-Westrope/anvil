package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// changeCommandTimeout bounds each git or gh command a changes read runs.
const changeCommandTimeout = 10 * time.Second

var errNoPR = errors.New("no pull request")

// changeReader reads what a lead changed, one entry per worktree it wrote
// to, from git and, for the pull request, gh.
type changeReader struct {
	git func(ctx context.Context, dir string, args ...string) (string, error)
	gh  func(ctx context.Context, dir string, args ...string) (string, error)
}

func newChangeReader() changeReader { return changeReader{git: runGit, gh: runGH} }

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return run(ctx, dir, "git", args...)
}

func runGH(ctx context.Context, dir string, args ...string) (string, error) {
	return run(ctx, dir, "gh", args...)
}

func run(ctx context.Context, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, changeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New(strings.TrimSpace(name + " " + args[0] + ": " + err.Error() + ": " + stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// read returns the changes in the worktrees holding files, the absolute
// paths a lead wrote. Paths outside any worktree are skipped.
func (r changeReader) read(ctx context.Context, files []string) []api.LeadChange {
	byWorktree := r.worktrees(ctx, files)
	worktrees := make([]string, 0, len(byWorktree))
	for top := range byWorktree {
		worktrees = append(worktrees, top)
	}
	slices.Sort(worktrees)
	out := make([]api.LeadChange, 0, len(worktrees))
	for _, top := range worktrees {
		paths := byWorktree[top]
		slices.Sort(paths)
		out = append(out, r.change(ctx, top, paths))
	}
	return out
}

// worktrees groups files by the worktree holding them, as paths relative
// to it. Files outside any worktree are left out.
func (r changeReader) worktrees(ctx context.Context, files []string) map[string][]string {
	byWorktree := map[string][]string{}
	tops := map[string]string{}
	for _, f := range files {
		dir := existingDir(f)
		top, ok := tops[dir]
		if !ok {
			top = r.toplevel(ctx, dir)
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
	return byWorktree
}

// existingDir is the deepest existing directory above path.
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

// toplevel returns the resolved root of the worktree holding dir, or ""
// outside one.
func (r changeReader) toplevel(ctx context.Context, dir string) string {
	top, err := r.git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	top, err = filepath.EvalSymlinks(top)
	if err != nil {
		return ""
	}
	return top
}

// resolvedPath resolves symlinks in path's deepest existing directory, so
// it compares with git's resolved worktree root.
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
	c.PR = r.pullRequest(ctx, top, c.Branch)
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

// defaultBranch returns the remote's default branch, "" with no remote
// default, and the branch that counts as default here: the remote's, else
// init.defaultBranch, else main or master, whichever exists.
func (r changeReader) defaultBranch(ctx context.Context, top string) (remote, local string) {
	if head, err := r.git(ctx, top, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		remote = strings.TrimPrefix(head, "origin/")
		return remote, remote
	}
	candidates := []string{"main", "master"}
	if configured, err := r.git(ctx, top, "config", "init.defaultBranch"); err == nil && configured != "" {
		candidates = append([]string{configured}, candidates...)
	}
	for _, b := range candidates {
		if _, err := r.git(ctx, top, "rev-parse", "--verify", "--quiet", "refs/heads/"+b); err == nil {
			return "", b
		}
	}
	return "", ""
}

// routeKeys returns, per worktree holding files, only what review routing
// matches on: worktree, branch and whether it's the default branch. It
// runs no gh and counts no lines, so routing stays quick.
func (r changeReader) routeKeys(ctx context.Context, files []string) []api.LeadChange {
	var out []api.LeadChange
	for top := range r.worktrees(ctx, files) {
		c := api.LeadChange{Worktree: top}
		c.Branch, _ = r.git(ctx, top, "symbolic-ref", "--short", "HEAD")
		_, localDefault := r.defaultBranch(ctx, top)
		c.OnDefaultBranch = localDefault != "" && c.Branch == localDefault
		out = append(out, c)
	}
	return out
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

// files counts each of paths' lines added and deleted since compare,
// uncommitted changes included; an untracked file counts as all added.
// Paths with no change are left out.
func (r changeReader) files(ctx context.Context, top, compare string, paths []string) []api.ChangedFile {
	counted := map[string]api.ChangedFile{}
	args := append([]string{"diff", "--numstat", compare, "--"}, paths...)
	if out, err := r.git(ctx, top, args...); err == nil {
		for line := range strings.SplitSeq(out, "\n") {
			fields := strings.SplitN(line, "\t", 3)
			if len(fields) != 3 {
				continue
			}
			added, _ := strconv.Atoi(fields[0])
			deleted, _ := strconv.Atoi(fields[1])
			counted[fields[2]] = api.ChangedFile{Path: fields[2], Added: added, Deleted: deleted}
		}
	}
	untrackedArgs := append([]string{"ls-files", "--others", "--exclude-standard", "--"}, paths...)
	if out, err := r.git(ctx, top, untrackedArgs...); err == nil && out != "" {
		for path := range strings.SplitSeq(out, "\n") {
			raw, err := os.ReadFile(filepath.Join(top, path))
			if err != nil {
				continue
			}
			counted[path] = api.ChangedFile{Path: path, Added: bytes.Count(raw, []byte("\n"))}
		}
	}
	out := make([]api.ChangedFile, 0, len(counted))
	for _, f := range counted {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b api.ChangedFile) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// failedChecks are the check run conclusions that count as failed.
var failedChecks = map[string]bool{
	"FAILURE": true, "CANCELLED": true, "TIMED_OUT": true, "ACTION_REQUIRED": true, "STARTUP_FAILURE": true,
}

// pullRequest reads branch's pull request with gh, or nil when it has
// none or gh can't tell.
func (r changeReader) pullRequest(ctx context.Context, top, branch string) *api.PullRequest {
	if branch == "" {
		return nil
	}
	out, err := r.gh(ctx, top, "pr", "view", branch, "--json", "number,url,state,isDraft,baseRefName,statusCheckRollup")
	if err != nil {
		return nil
	}
	var pr struct {
		Number      int    `json:"number"`
		URL         string `json:"url"`
		State       string `json:"state"`
		IsDraft     bool   `json:"isDraft"`
		BaseRefName string `json:"baseRefName"`
		// Checks mixes check runs (status, conclusion) and commit
		// statuses (state).
		Checks []struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			State      string `json:"state"`
		} `json:"statusCheckRollup"`
	}
	if json.Unmarshal([]byte(out), &pr) != nil || pr.Number == 0 {
		return nil
	}
	// A failure wins over pending, which wins over success: a failed
	// check needs attention however many still run.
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
	}
}
