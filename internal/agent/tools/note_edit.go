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
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/diff"
	"github.com/Broderick-Westrope/anvil/internal/fsext"
	"github.com/Broderick-Westrope/anvil/internal/gitsafe"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

const NoteEditToolName = "note_edit"

const noteEditGitTimeout = 60 * time.Second

const noteEditGitWaitDelay = 2 * time.Second

const noteEditMaxChars = 500

// noteEditMaxStderr caps the git output a failure reports.
const noteEditMaxStderr = 2000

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
			description := fmt.Sprintf("Record %q in %s", firstLineOf(params.NewString), edit.path)
			if params.OldString != "" {
				description = fmt.Sprintf("Replace %q with %q in %s", firstLineOf(params.OldString), firstLineOf(params.NewString), edit.path)
			}
			resp, granted, err := requestPermission(ctx, n.permissions, permission.CreatePermissionRequest{
				SessionID:   GetSessionFromContext(ctx),
				Path:        filepath.Dir(edit.path),
				ToolCallID:  call.ID,
				ToolName:    NoteEditToolName,
				Action:      "write",
				Description: description,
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

func firstLineOf(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

type noteEdit struct {
	message string
	branch  string
	path    string
	rel     string
	repo    string
	mode    os.FileMode
	old     string
	new     string
}

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errNoteRefused}, args...)...)
}

func (n noteEditor) plan(ctx context.Context, params NoteEditParams) (noteEdit, error) {
	message, err := checkRecord(params)
	if err != nil {
		return noteEdit{}, err
	}
	path, info, err := notePath(n.roots(), params.FilePath)
	if err != nil {
		return noteEdit{}, err
	}
	edit, err := n.committedNote(ctx, path, info)
	if err != nil {
		return noteEdit{}, err
	}
	updated, err := applyNoteEdit(edit.old, params.OldString, params.NewString)
	if err != nil {
		return noteEdit{}, err
	}
	if updated == edit.old {
		return noteEdit{}, refuse("the edit changes nothing")
	}
	edit.message = message
	edit.new = updated
	return edit, nil
}

// checkRecord holds a record to its caps and returns its commit message.
func checkRecord(params NoteEditParams) (string, error) {
	message := strings.TrimSpace(params.Message)
	if message == "" || strings.ContainsFunc(message, unicode.IsControl) {
		return "", refuse("message must be one line of plain text")
	}
	if utf8.RuneCountInString(message) > noteEditMaxMessageChars {
		return "", refuse("message is capped at %d characters", noteEditMaxMessageChars)
	}
	if params.OldString == "" && params.NewString == "" {
		return "", refuse("new_string is required to append")
	}
	if utf8.RuneCountInString(params.OldString) > noteEditMaxChars || utf8.RuneCountInString(params.NewString) > noteEditMaxChars {
		return "", refuse("old_string and new_string are capped at %d characters each; hand larger changes to a lead", noteEditMaxChars)
	}
	return message, nil
}

// notePath resolves filePath and holds it to the notes roots: an existing
// Markdown file outside .git.
func notePath(roots []string, filePath string) (string, os.FileInfo, error) {
	if len(roots) == 0 {
		return "", nil, refuse("no options.notes_roots are configured, so there is nowhere to record")
	}
	if !filepath.IsAbs(filePath) {
		return "", nil, refuse("file_path must be absolute")
	}
	path, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		return "", nil, refuse("note_edit only edits an existing file: %v", err)
	}
	if !slices.ContainsFunc(roots, func(root string) bool { return fsext.HasPrefix(path, root) }) {
		return "", nil, refuse("%s is outside options.notes_roots", path)
	}
	if slices.Contains(strings.Split(path, string(filepath.Separator)), ".git") {
		return "", nil, refuse("%s is inside .git", path)
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".md" && ext != ".markdown" {
		return "", nil, refuse("%s isn't a Markdown file", path)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, refuse("note_edit only edits an existing file")
	}
	return path, info, nil
}

// committedNote reads the note at path, refusing unless it's tracked on a
// branch and identical to HEAD, so a commit of it holds only the edit.
func (n noteEditor) committedNote(ctx context.Context, path string, info os.FileInfo) (noteEdit, error) {
	repo, err := n.git(ctx, filepath.Dir(path), "rev-parse", "--show-toplevel")
	if gitAnswered(err, 128) {
		return noteEdit{}, refuse("%s isn't in a git repo", path)
	}
	if err != nil {
		return noteEdit{}, err
	}
	rel, err := filepath.Rel(repo, path)
	if err != nil {
		return noteEdit{}, fmt.Errorf("place %s in %s: %w", path, repo, err)
	}
	branch, err := n.git(ctx, repo, "symbolic-ref", "--quiet", "HEAD")
	if gitAnswered(err, 1) {
		return noteEdit{}, refuse("%s's repo has a detached HEAD (a rebase or a checkout under way), so a commit would land off its branch; hand it to a lead", path)
	}
	if err != nil {
		return noteEdit{}, err
	}
	checks := []struct {
		args    []string
		refusal string
	}{
		{[]string{"ls-files", "--error-unmatch", "--", literal(path)}, "%s isn't tracked in its repo, so there's no commit to record on; hand it to a lead"},
		{[]string{"diff", "--cached", "--quiet", "--", literal(path)}, "%s has staged changes; hand it to a lead"},
	}
	for _, check := range checks {
		if _, err := n.git(ctx, repo, check.args...); err != nil {
			if gitAnswered(err, 1) {
				return noteEdit{}, refuse(check.refusal, path)
			}
			return noteEdit{}, err
		}
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return noteEdit{}, fmt.Errorf("read %s: %w", path, err)
	}
	old := string(content)
	committed, err := n.gitBytes(ctx, repo, "cat-file", "blob", "HEAD:"+filepath.ToSlash(rel))
	if err != nil {
		return noteEdit{}, err
	}
	staged, err := n.git(ctx, repo, "ls-files", "--stage", "--", literal(path))
	if err != nil {
		return noteEdit{}, err
	}
	modeChanged := runtime.GOOS != "windows" && strings.HasPrefix(staged, "100755") != (info.Mode().Perm()&0o111 != 0)
	if string(committed) != old || modeChanged {
		return noteEdit{}, refuse("%s has uncommitted changes; hand it to a lead", path)
	}
	return noteEdit{branch: branch, path: path, rel: filepath.ToSlash(rel), repo: repo, mode: info.Mode(), old: old}, nil
}

func applyNoteEdit(content, oldText, newText string) (string, error) {
	if oldText == "" {
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		if !strings.HasSuffix(newText, "\n") {
			newText += "\n"
		}
		return content + newText, nil
	}
	index := strings.Index(content, oldText)
	switch {
	case index < 0:
		return "", refuse("old_string not found in the file; it must match exactly")
	case index != strings.LastIndex(content, oldText):
		return "", refuse("old_string appears more than once; include more context")
	}
	return content[:index] + newText + content[index+len(oldText):], nil
}

func (n noteEditor) commit(ctx context.Context, e noteEdit) (string, error) {
	before, err := n.lastCommit(ctx, e)
	if err != nil {
		return "", err
	}
	current, err := os.ReadFile(e.path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", e.path, err)
	}
	if string(current) != e.old {
		return "", fmt.Errorf("%s changed while waiting for permission; read it again and retry", e.path)
	}
	if err := replaceFile(e.path, e.new, e.mode); err != nil {
		return "", fmt.Errorf("write %s: %w", e.path, err)
	}
	_, commitErr := n.git(ctx, e.repo, "commit", "--quiet", "--only", "--message", e.message, "--", literal(e.path))
	afterCancel := context.WithoutCancel(ctx)
	sha, landed, err := n.landed(afterCancel, e, before, commitErr)
	if landed || err != nil {
		return sha, err
	}
	return "", putBack(e, commitErr)
}

// landed reports whether e's commit is in HEAD. Git can fail, time out or be
// cancelled after the commit lands (a post-commit hook), so its exit status
// alone doesn't say; the path's last commit and HEAD's copy of it do.
func (n noteEditor) landed(ctx context.Context, e noteEdit, before string, commitErr error) (string, bool, error) {
	after, headErr := n.lastCommit(ctx, e)
	if headErr != nil {
		// Git said the commit succeeded and HEAD can't be read to check it.
		if commitErr == nil {
			return "", true, nil
		}
		return "", false, fmt.Errorf("commit %s: %w; whether it landed is unknown, so the file is left as it is: %w", e.path, commitErr, headErr)
	}
	committed, err := n.gitBytes(ctx, e.repo, "cat-file", "blob", "HEAD:"+e.rel)
	if after != before && err == nil && string(committed) == e.new {
		return after, true, nil
	}
	if commitErr == nil {
		return "", false, fmt.Errorf("committed %s, but HEAD no longer holds the edit (a hook replaced or reset the commit), so the file is left as it is", e.path)
	}
	return "", false, nil
}

// replaceFile swaps path for a new file holding content, so a failed write
// leaves the old file whole and a hard link elsewhere keeps its content.
func replaceFile(path, content string, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".note-edit-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.WriteString(content)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr, os.Chmod(tmp.Name(), mode.Perm())); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func putBack(e noteEdit, commitErr error) error {
	current, err := os.ReadFile(e.path)
	if err != nil || string(current) != e.new {
		return fmt.Errorf("commit %s: %w; the file changed meanwhile, so it was left as it is", e.path, commitErr)
	}
	if err := replaceFile(e.path, e.old, e.mode); err != nil {
		return fmt.Errorf("commit %s: %w; restoring the file also failed, so it is left edited: %w", e.path, commitErr, err)
	}
	return fmt.Errorf("commit %s, so the file was put back: %w", e.path, commitErr)
}

func (n noteEditor) lastCommit(ctx context.Context, e noteEdit) (string, error) {
	sha, err := n.git(ctx, e.repo, "log", "-1", "--format=%h", "--", literal(e.path))
	if err != nil {
		return "", fmt.Errorf("read the last commit to %s: %w", e.path, err)
	}
	return sha, nil
}

func (n noteEditor) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := n.gitBytes(ctx, dir, args...)
	return strings.TrimSpace(string(out)), err
}

// gitBytes runs git in dir under n's timeout, with gitsafe's config, and its
// read environment for anything but the commit. A timed-out git gets
// SIGTERM, so it removes its lock files, and exec kills it if it hasn't
// exited noteEditGitWaitDelay later, which is all Windows gets.
func (n noteEditor) gitBytes(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()
	var stderr bytes.Buffer
	argv := append(append([]string{"-C", dir}, gitsafe.Config...), args...)
	cmd := exec.CommandContext(ctx, "git", argv...)
	if args[0] != "commit" {
		cmd.Env = append(os.Environ(), gitsafe.ReadEnv)
	}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = noteEditGitWaitDelay
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("timed out after %s: %w", n.timeout, err)
	}
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, tail(strings.TrimSpace(stderr.String()), noteEditMaxStderr))
	}
	return out, nil
}

// literal is path as a pathspec git matches exactly, so a file named with
// glob characters can't sweep in its siblings. It's per path rather than
// GIT_LITERAL_PATHSPECS, which the commit's hooks would inherit.
func literal(path string) string {
	return ":(literal)" + path
}

// tail is the last max runes of s, so a noisy hook can't flood the chief's
// context.
func tail(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return "..." + string(runes[len(runes)-maxRunes:])
}

func gitAnswered(err error, code int) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == code
}
