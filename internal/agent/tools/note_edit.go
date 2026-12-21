package tools

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/diff"
	"github.com/Broderick-Westrope/anvil/internal/fsext"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

const NoteEditToolName = "note_edit"

const noteEditGitTimeout = 60 * time.Second

const noteEditGitWaitDelay = 2 * time.Second

const noteEditMaxChars = 500

const noteEditMaxMessageChars = 120

//go:embed note_edit.md
var noteEditDescription string

type NoteEditParams struct {
	FilePath  string `json:"file_path" description:"Absolute path to an existing, committed Markdown file under options.notes_roots"`
	OldString string `json:"old_string,omitempty" description:"Exact text to replace, found once in the file; leave empty to append new_string as a new line at the end"`
	NewString string `json:"new_string" description:"The replacement text (empty deletes old_string), or the line to append"`
	Message   string `json:"message" description:"One-line commit message"`
}

var errNoteRefused = errors.New("refused")

// NewNoteEditTool builds the chief's note_edit tool: one exact replace or
// append in one committed Markdown file under roots, committed alone in its
// repo and never pushed. roots returns options.notes_roots resolved.
func NewNoteEditTool(permissions permission.Service, roots func() []string) fantasy.AgentTool {
	return newNoteEditTool(noteEditor{permissions: permissions, roots: roots, timeout: noteEditGitTimeout})
}

type noteEditor struct {
	permissions permission.Service
	roots       func() []string
	timeout     time.Duration
}

func newNoteEditTool(n noteEditor) fantasy.AgentTool {
	return fantasy.NewAgentTool(NoteEditToolName, noteEditDescription,
		func(ctx context.Context, params NoteEditParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			edit, err := n.plan(ctx, params)
			if errors.Is(err, errNoteRefused) {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			diffText, _, _ := diff.GenerateDiff(edit.old, edit.new, edit.path)
			resp, granted, err := requestPermission(ctx, n.permissions, permission.CreatePermissionRequest{
				SessionID:   GetSessionFromContext(ctx),
				Path:        filepath.Dir(edit.path),
				ToolCallID:  call.ID,
				ToolName:    NoteEditToolName,
				Action:      "write",
				Description: describeRecord(params, edit.path),
				Params:      EditPermissionsParams{FilePath: edit.path, OldContent: edit.old, NewContent: edit.new},
				Input:       edit.path,
				Content:     params.NewString,
				Diff:        diffText,
			})
			if !granted {
				return resp, err
			}
			again, err := n.plan(ctx, params)
			if errors.Is(err, errNoteRefused) {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			if again != edit {
				return fantasy.NewTextErrorResponse(edit.path + " changed while waiting for permission; read it again and retry"), nil
			}
			sha, err := n.commit(ctx, edit)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			if sha == "" {
				return fantasy.NewTextResponse(fmt.Sprintf("Recorded: %s (%s)", edit.path, edit.message)), nil
			}
			return fantasy.NewTextResponse(fmt.Sprintf("Recorded: %s (%s: %s)", edit.path, sha, edit.message)), nil
		})
}

func describeRecord(params NoteEditParams, path string) string {
	if params.OldString == "" {
		return fmt.Sprintf("Record %q in %s", firstLineOf(params.NewString), path)
	}
	return fmt.Sprintf("Replace %q with %q in %s", firstLineOf(params.OldString), firstLineOf(params.NewString), path)
}

func firstLineOf(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

type noteEdit struct {
	message string
	path    string
	repo    string
	mode    os.FileMode
	old     string
	new     string
}

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errNoteRefused}, args...)...)
}

func (n noteEditor) plan(ctx context.Context, params NoteEditParams) (noteEdit, error) {
	roots := n.roots()
	message := strings.TrimSpace(params.Message)
	if message == "" || strings.ContainsFunc(message, unicode.IsControl) {
		return noteEdit{}, refuse("message must be one line of plain text")
	}
	if utf8.RuneCountInString(message) > noteEditMaxMessageChars {
		return noteEdit{}, refuse("message is capped at %d characters", noteEditMaxMessageChars)
	}
	if params.OldString == "" && params.NewString == "" {
		return noteEdit{}, refuse("new_string is required to append")
	}
	if utf8.RuneCountInString(params.OldString) > noteEditMaxChars || utf8.RuneCountInString(params.NewString) > noteEditMaxChars {
		return noteEdit{}, refuse("old_string and new_string are capped at %d characters each; hand larger changes to a lead", noteEditMaxChars)
	}
	if len(roots) == 0 {
		return noteEdit{}, refuse("no options.notes_roots are configured, so there is nowhere to record")
	}
	if !filepath.IsAbs(params.FilePath) {
		return noteEdit{}, refuse("file_path must be absolute")
	}
	path, err := filepath.EvalSymlinks(params.FilePath)
	if err != nil {
		return noteEdit{}, refuse("note_edit only edits an existing file: %v", err)
	}
	if !slices.ContainsFunc(roots, func(root string) bool { return fsext.HasPrefix(path, root) }) {
		return noteEdit{}, refuse("%s is outside options.notes_roots", path)
	}
	if slices.Contains(strings.Split(path, string(filepath.Separator)), ".git") {
		return noteEdit{}, refuse("%s is inside .git", path)
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".md" && ext != ".markdown" {
		return noteEdit{}, refuse("%s isn't a Markdown file", path)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return noteEdit{}, refuse("note_edit only edits an existing file")
	}
	repo, err := n.git(ctx, filepath.Dir(path), "rev-parse", "--show-toplevel")
	if err != nil {
		return noteEdit{}, refuse("%s isn't in a git repo", path)
	}
	if _, err := n.git(ctx, repo, "symbolic-ref", "--quiet", "HEAD"); err != nil {
		return noteEdit{}, refuse("%s's repo has a detached HEAD (a rebase or a checkout under way), so a commit would land off its branch; hand it to a lead", path)
	}
	if _, err := n.git(ctx, repo, "ls-files", "--error-unmatch", "--", path); err != nil {
		return noteEdit{}, refuse("%s isn't tracked in its repo, so there's no commit to record on; hand it to a lead", path)
	}
	status, err := n.git(ctx, repo, "status", "--porcelain", "--", path)
	if err != nil {
		return noteEdit{}, fmt.Errorf("git status %s: %w", path, err)
	}
	if status != "" {
		return noteEdit{}, refuse("%s has uncommitted changes; hand it to a lead", path)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return noteEdit{}, fmt.Errorf("read %s: %w", path, err)
	}
	old := string(content)
	rel, err := filepath.Rel(repo, path)
	if err != nil {
		return noteEdit{}, fmt.Errorf("place %s in %s: %w", path, repo, err)
	}
	committed, err := n.gitBytes(ctx, repo, "show", "HEAD:"+filepath.ToSlash(rel))
	if err != nil || string(committed) != old {
		return noteEdit{}, refuse("%s doesn't match its last commit; hand it to a lead", path)
	}
	updated, err := applyNoteEdit(old, params.OldString, params.NewString)
	if err != nil {
		return noteEdit{}, err
	}
	if updated == old {
		return noteEdit{}, refuse("the edit changes nothing")
	}
	return noteEdit{message: message, path: path, repo: repo, mode: info.Mode(), old: old, new: updated}, nil
}

func applyNoteEdit(content, old, new string) (string, error) {
	if old == "" {
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		if !strings.HasSuffix(new, "\n") {
			new += "\n"
		}
		return content + new, nil
	}
	switch strings.Count(content, old) {
	case 0:
		return "", refuse("old_string not found in the file; it must match exactly")
	case 1:
		return strings.Replace(content, old, new, 1), nil
	default:
		return "", refuse("old_string appears more than once; include more context")
	}
}

func (n noteEditor) commit(ctx context.Context, e noteEdit) (string, error) {
	before, err := n.lastCommit(ctx, e)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(e.path, []byte(e.new), e.mode.Perm()); err != nil {
		return "", fmt.Errorf("write %s: %w", e.path, err)
	}
	_, commitErr := n.git(ctx, e.repo, "commit", "--quiet", "--only", "--message", e.message, "--", e.path)
	afterCancel := context.WithoutCancel(ctx)
	sha, landed, err := n.landed(afterCancel, e, before, commitErr)
	if landed || err != nil {
		return sha, err
	}
	return "", putBack(e, commitErr)
}

// landed reports whether e's commit is in HEAD. Git can fail, time out or be
// cancelled after the commit lands (a post-commit hook), so its exit status
// alone doesn't say; the path's last commit and HEAD's copy of the file do.
func (n noteEditor) landed(ctx context.Context, e noteEdit, before string, commitErr error) (string, bool, error) {
	after, headErr := n.lastCommit(ctx, e)
	if commitErr == nil {
		return after, true, nil
	}
	if headErr != nil {
		return "", false, fmt.Errorf("commit %s: %w; whether it landed is unknown, so the file is left as it is: %w", e.path, commitErr, headErr)
	}
	if after == before {
		return "", false, nil
	}
	_, dirty := n.git(ctx, e.repo, "diff", "--quiet", "HEAD", "--", e.path)
	return after, dirty == nil, nil
}

func putBack(e noteEdit, commitErr error) error {
	current, err := os.ReadFile(e.path)
	if err != nil || string(current) != e.new {
		return fmt.Errorf("commit %s: %w; the file changed meanwhile, so it was left as it is", e.path, commitErr)
	}
	if err := os.WriteFile(e.path, []byte(e.old), e.mode.Perm()); err != nil {
		return fmt.Errorf("commit %s: %w; restoring the file also failed, so it is left edited: %w", e.path, commitErr, err)
	}
	return fmt.Errorf("commit %s, so the file was put back: %w", e.path, commitErr)
}

func (n noteEditor) lastCommit(ctx context.Context, e noteEdit) (string, error) {
	sha, err := n.git(ctx, e.repo, "log", "-1", "--format=%h", "--", e.path)
	if err != nil {
		return "", fmt.Errorf("read the last commit to %s: %w", e.path, err)
	}
	return sha, nil
}

// noteEditGitConfig keeps a notes repo's own config from running commands in
// the chief's process, as the change reader does, and log.showSignature from
// adding signature text to a sha.
var noteEditGitConfig = []string{"-c", "core.fsmonitor=false", "-c", "diff.external=", "-c", "log.showSignature=false"}

func (n noteEditor) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := n.gitBytes(ctx, dir, args...)
	return strings.TrimSpace(string(out)), err
}

// gitBytes runs git in dir under n's timeout. Pathspecs are literal, so a
// file named with glob characters can't sweep in its siblings, and optional
// locks are off, so a read never blocks a lead's git in the same repo. A
// timed-out git gets SIGTERM, so it removes its lock files, and exec kills
// it if it hasn't exited noteEditGitWaitDelay later, which is all Windows
// gets.
func (n noteEditor) gitBytes(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()
	var stderr bytes.Buffer
	argv := append(append([]string{"-C", dir}, noteEditGitConfig...), args...)
	cmd := exec.CommandContext(ctx, "git", argv...)
	cmd.Env = append(os.Environ(), "GIT_LITERAL_PATHSPECS=1", "GIT_OPTIONAL_LOCKS=0")
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = noteEditGitWaitDelay
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
