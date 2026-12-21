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
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/diff"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

const NoteEditToolName = "note_edit"

// noteEditGitTimeout stops a git command that hangs, such as a signer
// waiting on the user or a slow hook, so the chief isn't held.
const noteEditGitTimeout = 60 * time.Second

// noteEditGitWaitDelay is how long a timed-out git gets to exit after
// SIGTERM, which lets it remove its lock files, before it is killed.
const noteEditGitWaitDelay = 2 * time.Second

// noteEditMaxChars caps old_string and new_string in characters, so the
// tool stays a way to record a line and anything larger goes to a lead.
const noteEditMaxChars = 500

// noteEditMaxMessageChars caps the commit message, so a record can't move
// into it past noteEditMaxChars.
const noteEditMaxMessageChars = 120

//go:embed note_edit.md
var noteEditDescription string

type NoteEditParams struct {
	FilePath  string `json:"file_path" description:"Absolute path to an existing, committed Markdown file under options.notes_roots"`
	OldString string `json:"old_string,omitempty" description:"Exact text to replace, found once in the file; leave empty to append new_string as a new line at the end"`
	NewString string `json:"new_string" description:"The replacement text (empty deletes old_string), or the line to append"`
	Message   string `json:"message" description:"One-line commit message"`
}

// errNoteRefused is a refusal the chief can act on, as opposed to a failure.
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
			if again.old != edit.old {
				return fantasy.NewTextErrorResponse(edit.path + " changed while waiting for permission; read it again and retry"), nil
			}
			sha, err := n.commit(ctx, edit, strings.TrimSpace(params.Message))
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			if sha == "" {
				return fantasy.NewTextResponse(fmt.Sprintf("Recorded: %s (%s)", edit.path, params.Message)), nil
			}
			return fantasy.NewTextResponse(fmt.Sprintf("Recorded: %s (%s: %s)", edit.path, sha, params.Message)), nil
		})
}

// describeRecord is the prompt's description, which the GUI shows alone:
// the first lines of what's added and, for a replace, what's removed.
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
	path string
	repo string
	mode os.FileMode
	old  string
	new  string
}

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errNoteRefused}, args...)...)
}

// plan checks params against every rule and returns the edit to make,
// without touching the file.
func (n noteEditor) plan(ctx context.Context, params NoteEditParams) (noteEdit, error) {
	roots := n.roots()
	if msg := strings.TrimSpace(params.Message); msg == "" || strings.ContainsAny(msg, "\r\n") {
		return noteEdit{}, refuse("message must be one line")
	}
	if utf8.RuneCountInString(params.Message) > noteEditMaxMessageChars {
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
	if !slices.ContainsFunc(roots, func(root string) bool { return within(root, path) }) {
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
	updated, err := applyNoteEdit(old, params.OldString, params.NewString)
	if err != nil {
		return noteEdit{}, err
	}
	return noteEdit{path: path, repo: repo, mode: info.Mode(), old: old, new: updated}, nil
}

// applyNoteEdit replaces the one occurrence of old in content with new, or
// appends new as a line of its own when old is empty.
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

// commit writes the edit and commits only its path, ignoring anything else
// staged. It counts the commit as landed when git says so, or when the
// path's last commit changed and the file matches HEAD, since git can fail,
// time out or be cancelled after the commit lands (a post-commit hook).
// Those checks and any restore run even if ctx is cancelled. When it didn't
// land, the file is put back unless something else has written it since.
// The sha is "" when the commit landed but couldn't be read back.
func (n noteEditor) commit(ctx context.Context, e noteEdit, message string) (string, error) {
	before, err := n.lastCommit(ctx, e)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(e.path, []byte(e.new), e.mode.Perm()); err != nil {
		return "", fmt.Errorf("write %s: %w", e.path, err)
	}
	_, commitErr := n.git(ctx, e.repo, "commit", "--quiet", "--only", "--message", message, "--", e.path)
	settle := context.WithoutCancel(ctx)
	after, headErr := n.lastCommit(settle, e)
	if commitErr == nil {
		return after, nil
	}
	if headErr != nil {
		return "", fmt.Errorf("commit %s: %w; whether it landed is unknown, so the file is left as it is: %w", e.path, commitErr, headErr)
	}
	if after != before {
		if _, err := n.git(settle, e.repo, "diff", "--quiet", "HEAD", "--", e.path); err == nil {
			return after, nil
		}
	}
	current, err := os.ReadFile(e.path)
	if err != nil || string(current) != e.new {
		return "", fmt.Errorf("commit %s: %w; the file changed meanwhile, so it was left as it is", e.path, commitErr)
	}
	if err := os.WriteFile(e.path, []byte(e.old), e.mode.Perm()); err != nil {
		return "", fmt.Errorf("commit %s: %w; restoring the file also failed, so it is left edited: %w", e.path, commitErr, err)
	}
	return "", fmt.Errorf("commit %s, so the file was put back: %w", e.path, commitErr)
}

// lastCommit is the short sha of the last commit to touch e's path, so
// another writer's commit elsewhere in the repo doesn't count as e's.
func (n noteEditor) lastCommit(ctx context.Context, e noteEdit) (string, error) {
	sha, err := n.git(ctx, e.repo, "log", "-1", "--format=%h", "--", e.path)
	if err != nil {
		return "", fmt.Errorf("read the last commit to %s: %w", e.path, err)
	}
	return sha, nil
}

// git runs git in dir under n's timeout. A timed-out git gets SIGTERM, so it
// removes its lock files, and exec kills it if it hasn't exited after
// noteEditGitWaitDelay, as it does on Windows, which has no SIGTERM.
func (n noteEditor) git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = noteEditGitWaitDelay
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// within reports whether path is root or under it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}
