package apiserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

type ownCommits struct {
	list      []api.LeadCommit
	base      string
	head      string
	onlyLeads bool
}

// Git stamps the commit before signing it and writes the entry after, so a
// slow signer needs room.
const newCommitSlack = 60

const reflogScan = 5000

// reflogReadLimit caps how much of a reflog's tail is read; an agent can
// replace the file with anything.
const reflogReadLimit = 4 << 20

func (r changeReader) commitsIn(ctx context.Context, top, tag string, logs repoLogs) (ownCommits, error) {
	log := logs.of(ctx, r, top)
	if !log.tags[tag] {
		return ownCommits{}, log.errs[top]
	}
	log.resolve(ctx, r, top)
	logErr := errors.Join(log.errs[top], log.commitErr)
	var candidates []string
	for _, sha := range log.made[top] {
		if log.owner[sha] == tag {
			candidates = append(candidates, sha)
		}
	}
	if len(candidates) == 0 {
		return ownCommits{}, logErr
	}
	reached, err := r.reachedOf(ctx, top, candidates)
	if err != nil {
		return ownCommits{}, errors.Join(logErr, err)
	}
	var out ownCommits
	merges := false
	for _, sha := range candidates {
		if !reached[sha] {
			continue
		}
		made := log.commits[sha]
		if len(out.list) == 0 {
			out.base = made.firstParent()
		}
		merges = merges || len(made.parents) > 1
		out.head = sha
		out.list = append(out.list, api.LeadCommit{SHA: sha, Subject: made.subject, CommittedAt: made.committed * 1000})
	}
	if len(out.list) == 0 {
		return ownCommits{}, logErr
	}
	args := []string{"rev-list", "HEAD", "--branches", "--not", "--remotes"}
	if out.base != "" {
		args = append(args, out.base)
	}
	unpushed, err := r.revSet(ctx, top, args...)
	if err != nil {
		return ownCommits{}, errors.Join(logErr, err)
	}
	for i := range out.list {
		out.list[i].Pushed = !unpushed[out.list[i].SHA]
	}
	if out.base == "" || merges {
		out.base = ""
		out.head = ""
		return out, logErr
	}
	inRange, err := r.revSet(ctx, top, "rev-list", out.base+".."+out.head)
	if err != nil {
		return ownCommits{}, errors.Join(logErr, err)
	}
	for _, c := range out.list {
		if !inRange[c.SHA] {
			out.base = ""
			out.head = ""
			return out, logErr
		}
	}
	out.onlyLeads = len(inRange) == len(out.list)
	return out, logErr
}

type repoLogs map[string]*repoLog

type repoLog struct {
	entries []reflogEntry
	tags    map[string]bool
	// errs holds each worktree's reflog error, so one broken worktree
	// fails only reads of itself.
	errs      map[string]error
	commitErr error
	resolved  bool
	commits   map[string]commitInfo
	made      map[string][]string
	owner     map[string]string
}

func (l repoLogs) of(ctx context.Context, r changeReader, top string) *repoLog {
	key := r.commonDir(ctx, top)
	if log, ok := l[key]; ok {
		return log
	}
	log := &repoLog{tags: map[string]bool{}, errs: map[string]error{}}
	worktrees, _ := r.linkedWorktrees(ctx, top)
	for _, worktree := range worktrees {
		entries, err := r.reflog(ctx, worktree)
		if err != nil {
			log.errs[worktree] = err
		}
		log.entries = append(log.entries, entries...)
	}
	slices.SortStableFunc(log.entries, func(a, b reflogEntry) int { return cmp.Compare(a.at, b.at) })
	for _, e := range log.entries {
		log.tags[e.tag] = true
	}
	l[key] = log
	return log
}

func (log *repoLog) resolve(ctx context.Context, r changeReader, top string) {
	if log.resolved {
		return
	}
	log.resolved = true
	log.made = map[string][]string{}
	log.owner = map[string]string{}
	var shas []string
	for _, e := range log.entries {
		shas = append(shas, e.old, e.new)
	}
	log.commits, log.commitErr = r.readCommits(ctx, top, shas)
	firstOwner := map[commitIdentity]string{}
	for _, e := range log.entries {
		if !log.madeCommit(e) {
			continue
		}
		made := log.commits[e.new]
		owner, known := firstOwner[made.identity()]
		if !known {
			owner = ""
			if made.authorEmail == e.committerEmail {
				owner = e.tag
			}
			firstOwner[made.identity()] = owner
		}
		if _, seen := log.owner[e.new]; !seen {
			log.owner[e.new] = owner
			log.made[e.worktree] = append(log.made[e.worktree], e.new)
		}
	}
}

// madeCommit reports whether e made its new commit, as a commit, merge,
// rebase pick, cherry-pick, revert or amend does, rather than moving HEAD
// onto one.
func (log *repoLog) madeCommit(e reflogEntry) bool {
	made := log.commits[e.new]
	old := log.commits[e.old]
	parent := made.firstParent()
	follows := parent == e.old || parent == old.firstParent()
	if parent == "" {
		follows = strings.Trim(e.old, "0") == ""
	}
	age := e.at - made.committed
	return e.old != e.new && follows && age >= 0 && age <= newCommitSlack
}

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func (r changeReader) reachedOf(ctx context.Context, top string, shas []string) (map[string]bool, error) {
	args := []string{"rev-list", "HEAD", "--branches"}
	if base, err := r.git(ctx, top, append([]string{"merge-base", "--octopus"}, shas...)...); err == nil {
		args = append(args, "--not", base+"^@")
	}
	return r.revSet(ctx, top, args...)
}

type reflogEntry struct {
	worktree       string
	old            string
	new            string
	at             int64
	committerEmail string
	tag            string
}

// A reflog line is "<old> <new> <name> <<email>> <unix> <zone>\t<msg>" and
// its message "<action>: <rest>"; a rebase's start step and a fast-forward
// never make a commit.
func (r changeReader) reflog(ctx context.Context, top string) ([]reflogEntry, error) {
	raw, err := r.reflogTail(ctx, top)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(raw, "\n")
	lines = lines[max(0, len(lines)-reflogScan):]
	var entries []reflogEntry
	for _, line := range lines {
		head, msg, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		action, rest, _ := strings.Cut(msg, ": ")
		if strings.HasSuffix(action, " (start)") || rest == "Fast-forward" {
			continue
		}
		fields := strings.Fields(head)
		if len(fields) < 5 || !commitHash.MatchString(fields[0]) || !commitHash.MatchString(fields[1]) {
			continue
		}
		at, err := strconv.ParseInt(fields[len(fields)-2], 10, 64)
		if err != nil {
			continue
		}
		entries = append(entries, reflogEntry{
			worktree: top, old: fields[0], new: fields[1], at: at,
			committerEmail: strings.Trim(fields[len(fields)-3], "<>"), tag: entryTag(action),
		})
	}
	return entries, nil
}

func (r changeReader) reflogTail(ctx context.Context, top string) (string, error) {
	path, err := r.git(ctx, top, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD")
	if err != nil {
		return "", fmt.Errorf("find the reflog of %s: %w", top, err)
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the reflog of %s: %w", top, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("read the reflog of %s: %s is not a regular file", top, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read the reflog of %s: %w", top, err)
	}
	defer f.Close()
	if _, err := f.Seek(max(0, info.Size()-reflogReadLimit), io.SeekStart); err != nil {
		return "", fmt.Errorf("read the reflog of %s: %w", top, err)
	}
	raw, err := io.ReadAll(io.LimitReader(f, reflogReadLimit))
	if err != nil {
		return "", fmt.Errorf("read the reflog of %s: %w", top, err)
	}
	return string(raw), nil
}

func entryTag(action string) string {
	_, rest, _ := strings.Cut(action, " ")
	if !strings.HasPrefix(rest, "anvil[") {
		return ""
	}
	end := strings.Index(rest, "]")
	after := rest[end+1:]
	if after != "" && !strings.HasPrefix(after, " (") {
		return ""
	}
	return rest[:end+1]
}

type commitInfo struct {
	parents     []string
	committed   int64
	authorEmail string
	authorDate  string
	subject     string
}

// commitIdentity is what a rebase or amend keeps of a commit. Every lead
// commits as the same author, often in the same second as another, so the
// subject is part of it.
type commitIdentity struct {
	authorEmail string
	authorDate  string
	subject     string
}

func (c commitInfo) identity() commitIdentity {
	return commitIdentity{authorEmail: c.authorEmail, authorDate: c.authorDate, subject: c.subject}
}

func (c commitInfo) firstParent() string {
	if len(c.parents) == 0 {
		return ""
	}
	return c.parents[0]
}

func (r changeReader) readCommits(ctx context.Context, top string, shas []string) (map[string]commitInfo, error) {
	info := map[string]commitInfo{}
	var known []string
	listed := map[string]bool{}
	for _, sha := range shas {
		if !listed[sha] {
			listed[sha] = true
			known = append(known, sha)
		}
	}
	for batch := range slices.Chunk(known, 500) {
		args := append([]string{"log", "--no-walk=unsorted", "--ignore-missing", "--format=%H%x1f%P%x1f%ct%x1f%ae%x1f%at%x1f%s", "--end-of-options"}, batch...)
		out, err := r.git(ctx, top, args...)
		if err != nil {
			return info, fmt.Errorf("read the commits of %s: %w", top, err)
		}
		for line := range strings.SplitSeq(out, "\n") {
			fields := strings.SplitN(line, "\x1f", 6)
			if len(fields) != 6 {
				continue
			}
			committed, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil {
				continue
			}
			info[fields[0]] = commitInfo{parents: strings.Fields(fields[1]), committed: committed, authorEmail: fields[3], authorDate: fields[4], subject: fields[5]}
		}
	}
	return info, nil
}

func (r changeReader) revSet(ctx context.Context, top string, args ...string) (map[string]bool, error) {
	out, err := r.git(ctx, top, args...)
	if err != nil {
		return nil, fmt.Errorf("list commits in %s: %w", top, err)
	}
	set := map[string]bool{}
	for sha := range strings.SplitSeq(out, "\n") {
		set[sha] = true
	}
	return set, nil
}

func (r changeReader) linkedWorktrees(ctx context.Context, top string) ([]string, error) {
	out, err := r.git(ctx, top, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return []string{top}, fmt.Errorf("list the worktrees of %s: %w", top, err)
	}
	var tops []string
	for field := range strings.SplitSeq(out, "\x00") {
		path, ok := strings.CutPrefix(field, "worktree ")
		if !ok {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			tops = append(tops, resolved)
		}
	}
	if !slices.Contains(tops, top) {
		tops = append(tops, top)
	}
	return tops, nil
}
