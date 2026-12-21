package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/stretchr/testify/require"
)

type notesRepo struct {
	root string
	repo string
	note string
}

func newNotesRepo(t *testing.T) notesRepo {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	repo := filepath.Join(root, "topic")
	require.NoError(t, os.Mkdir(repo, 0o755))
	hooks := filepath.Join(root, "no-hooks")
	require.NoError(t, os.Mkdir(hooks, 0o755))
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "config", "user.name", "Test")
	gitIn(t, repo, "config", "user.email", "test@example.com")
	gitIn(t, repo, "config", "commit.gpgsign", "false")
	gitIn(t, repo, "config", "core.hooksPath", hooks)
	note := filepath.Join(repo, "notes.md")
	require.NoError(t, os.WriteFile(note, []byte("# Notes\n\n- first\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "other.md"), []byte("other\n"), 0o644))
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "start")
	return notesRepo{root: root, repo: repo, note: note}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

type recordingPermissions struct {
	mockPermissionService
	requests  []permission.CreatePermissionRequest
	deny      bool
	meanwhile func()
}

func (p *recordingPermissions) Request(_ context.Context, req permission.CreatePermissionRequest) (permission.RequestResult, error) {
	p.requests = append(p.requests, req)
	if p.meanwhile != nil {
		p.meanwhile()
	}
	return permission.RequestResult{Granted: !p.deny}, nil
}

func runNoteEdit(t *testing.T, perms permission.Service, roots []string, params NoteEditParams) fantasy.ToolResponse {
	t.Helper()
	return runNoteEditTool(t, NewNoteEditTool(perms, func() []string { return roots }), params)
}

func runNoteEditTool(t *testing.T, tool fantasy.AgentTool, params NoteEditParams) fantasy.ToolResponse {
	t.Helper()
	return runNoteEditToolIn(t, t.Context(), tool, params)
}

func runNoteEditToolIn(t *testing.T, ctx context.Context, tool fantasy.AgentTool, params NoteEditParams) fantasy.ToolResponse {
	t.Helper()
	input, err := json.Marshal(params)
	require.NoError(t, err)
	ctx = context.WithValue(ctx, SessionIDContextKey, "chief")
	resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "call", Name: NoteEditToolName, Input: string(input)})
	require.NoError(t, err)
	return resp
}

func TestNoteEditReplacesAndCommitsOnlyThatFile(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(r.repo, "other.md"), []byte("staged\n"), 0o644))
	gitIn(t, r.repo, "add", "other.md")
	perms := &recordingPermissions{}

	resp := runNoteEdit(t, perms, []string{r.root}, NoteEditParams{
		FilePath: r.note, OldString: "- first", NewString: "- first, decided", Message: "Record the decision",
	})

	require.False(t, resp.IsError, resp.Content)
	head := gitIn(t, r.repo, "rev-parse", "--short", "HEAD")
	require.Equal(t, "Recorded: "+r.note+" ("+head+": Record the decision)", resp.Content)
	content, err := os.ReadFile(r.note)
	require.NoError(t, err)
	require.Equal(t, "# Notes\n\n- first, decided\n", string(content))
	require.Equal(t, "notes.md", gitIn(t, r.repo, "show", "--name-only", "--format=", "HEAD"))
	require.Equal(t, "Record the decision", gitIn(t, r.repo, "log", "-1", "--format=%s"))
	require.Equal(t, "M  other.md", gitIn(t, r.repo, "status", "--porcelain"))
	require.Len(t, perms.requests, 1)
	require.Equal(t, NoteEditToolName, perms.requests[0].ToolName)
	require.Equal(t, r.note, perms.requests[0].Input)
	require.Contains(t, perms.requests[0].Diff, "+- first, decided")
	require.Equal(t, `Replace "- first" with "- first, decided" in `+r.note, perms.requests[0].Description)
}

func TestNoteEditAppendsOnItsOwnLine(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		start string
		want  string
	}{
		"ends with a newline":    {start: "# Notes\n", want: "# Notes\n- added\nmore\n"},
		"ends without a newline": {start: "# Notes", want: "# Notes\n- added\nmore\n"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newNotesRepo(t)
			require.NoError(t, os.WriteFile(r.note, []byte(tc.start), 0o644))
			gitIn(t, r.repo, "commit", "-q", "-am", "reset")

			perms := &recordingPermissions{}

			resp := runNoteEdit(t, perms, []string{r.root}, NoteEditParams{
				FilePath: r.note, NewString: "- added\nmore", Message: "Add a line",
			})

			require.False(t, resp.IsError, resp.Content)
			require.Equal(t, `Record "- added" in `+r.note, perms.requests[0].Description)
			content, err := os.ReadFile(r.note)
			require.NoError(t, err)
			require.Equal(t, tc.want, string(content))
			require.Empty(t, gitIn(t, r.repo, "status", "--porcelain"))
		})
	}
}

func TestNoteEditRefuses(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", noteEditMaxChars+1)
	tests := map[string]struct {
		setup   func(t *testing.T, r notesRepo) (roots []string, params NoteEditParams)
		denied  bool
		symlink bool
		want    string
	}{
		"no notes roots": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return nil, NoteEditParams{FilePath: r.note, NewString: "x", Message: "m"}
			},
			want: "no options.notes_roots",
		},
		"a relative path": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: "topic/notes.md", NewString: "x", Message: "m"}
			},
			want: "absolute",
		},
		"a file outside the roots": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{filepath.Join(r.root, "elsewhere")}, NoteEditParams{FilePath: r.note, NewString: "x", Message: "m"}
			},
			want: "outside options.notes_roots",
		},
		"a symlink in a root to a file outside it": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				outside, err := filepath.EvalSymlinks(t.TempDir())
				require.NoError(t, err)
				target := filepath.Join(outside, "secret.md")
				require.NoError(t, os.WriteFile(target, []byte("x\n"), 0o644))
				link := filepath.Join(r.repo, "link.md")
				require.NoError(t, os.Symlink(target, link))
				return []string{r.root}, NoteEditParams{FilePath: link, NewString: "x", Message: "m"}
			},
			symlink: true,
			want:    "outside options.notes_roots",
		},
		"a file in .git": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				path := filepath.Join(r.repo, ".git", "notes.md")
				require.NoError(t, os.WriteFile(path, []byte("x\n"), 0o644))
				return []string{r.root}, NoteEditParams{FilePath: path, NewString: "x", Message: "m"}
			},
			want: ".git",
		},
		"a file that isn't Markdown": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				path := filepath.Join(r.repo, "config.json")
				require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o644))
				gitIn(t, r.repo, "add", "config.json")
				gitIn(t, r.repo, "commit", "-q", "-m", "json")
				return []string{r.root}, NoteEditParams{FilePath: path, NewString: "x", Message: "m"}
			},
			want: "Markdown",
		},
		"a directory named like Markdown": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				path := filepath.Join(r.repo, "dir.md")
				require.NoError(t, os.Mkdir(path, 0o755))
				return []string{r.root}, NoteEditParams{FilePath: path, NewString: "x", Message: "m"}
			},
			want: "existing file",
		},
		"a file that doesn't exist": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: filepath.Join(r.repo, "new.md"), NewString: "x", Message: "m"}
			},
			want: "existing file",
		},
		"a file with uncommitted changes": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				require.NoError(t, os.WriteFile(r.note, []byte("# Notes\n\n- first\n- someone else's\n"), 0o644))
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x", Message: "m"}
			},
			want: "uncommitted changes",
		},
		"an untracked file": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				path := filepath.Join(r.repo, "draft.md")
				require.NoError(t, os.WriteFile(path, []byte("x\n"), 0o644))
				return []string{r.root}, NoteEditParams{FilePath: path, NewString: "x", Message: "m"}
			},
			want: "isn't tracked",
		},
		"an ignored file": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				require.NoError(t, os.WriteFile(filepath.Join(r.repo, ".gitignore"), []byte("ignored.md\n"), 0o644))
				gitIn(t, r.repo, "add", ".gitignore")
				gitIn(t, r.repo, "commit", "-q", "-m", "ignore")
				path := filepath.Join(r.repo, "ignored.md")
				require.NoError(t, os.WriteFile(path, []byte("x\n"), 0o644))
				return []string{r.root}, NoteEditParams{FilePath: path, NewString: "x", Message: "m"}
			},
			want: "isn't tracked",
		},
		"a file outside any git repo": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				path := filepath.Join(r.root, "loose.md")
				require.NoError(t, os.WriteFile(path, []byte("x\n"), 0o644))
				return []string{r.root}, NoteEditParams{FilePath: path, NewString: "x", Message: "m"}
			},
			want: "git repo",
		},
		"new text over the cap": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: long, Message: "m"}
			},
			want: "a lead",
		},
		"old text over the cap": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, OldString: long, NewString: "x", Message: "m"}
			},
			want: "a lead",
		},
		"old text not in the file": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, OldString: "- missing", NewString: "x", Message: "m"}
			},
			want: "not found",
		},
		"old text more than once": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, OldString: "s", NewString: "x", Message: "m"}
			},
			want: "more than once",
		},
		"an append with no text": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, Message: "m"}
			},
			want: "new_string",
		},
		"a message over the cap": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x", Message: strings.Repeat("m", noteEditMaxMessageChars+1)}
			},
			want: "message is capped",
		},
		"an edit that changes nothing": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, OldString: "- first", NewString: "- first", Message: "m"}
			},
			want: "changes nothing",
		},
		"a message with a control character": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x", Message: "a\x00b"}
			},
			want: "plain text",
		},
		"a file git is told to assume unchanged": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				gitIn(t, r.repo, "update-index", "--assume-unchanged", "notes.md")
				require.NoError(t, os.WriteFile(r.note, []byte("# Notes\n\n- first\n- private\n"), 0o644))
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x", Message: "m"}
			},
			want: "uncommitted changes",
		},
		"a file with staged changes": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				require.NoError(t, os.WriteFile(r.note, []byte("# Notes\n\n- staged\n"), 0o644))
				gitIn(t, r.repo, "add", "notes.md")
				require.NoError(t, os.WriteFile(r.note, []byte("# Notes\n\n- first\n"), 0o644))
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x", Message: "m"}
			},
			want: "staged changes",
		},
		"overlapping matches": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				require.NoError(t, os.WriteFile(r.note, []byte("ababa\n"), 0o644))
				gitIn(t, r.repo, "commit", "-q", "-am", "overlap")
				return []string{r.root}, NoteEditParams{FilePath: r.note, OldString: "aba", NewString: "x", Message: "m"}
			},
			want: "more than once",
		},
		"a detached HEAD": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				gitIn(t, r.repo, "checkout", "-q", "--detach")
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x", Message: "m"}
			},
			want: "detached HEAD",
		},
		"a message over one line": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x", Message: "one\ntwo"}
			},
			want: "one line",
		},
		"no message": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x"}
			},
			want: "one line",
		},
		"permission denied": {
			setup: func(t *testing.T, r notesRepo) ([]string, NoteEditParams) {
				return []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "x", Message: "m"}
			},
			denied: true,
			want:   "denied",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if tc.symlink && runtime.GOOS == "windows" {
				t.Skip("symlinks need privileges on Windows")
			}
			r := newNotesRepo(t)
			roots, params := tc.setup(t, r)
			before := gitIn(t, r.repo, "rev-parse", "HEAD")
			content, err := os.ReadFile(r.note)
			require.NoError(t, err)

			resp := runNoteEdit(t, &recordingPermissions{deny: tc.denied}, roots, params)

			require.True(t, resp.IsError, resp.Content)
			require.Contains(t, resp.Content, tc.want)
			require.Equal(t, before, gitIn(t, r.repo, "rev-parse", "HEAD"))
			after, err := os.ReadFile(r.note)
			require.NoError(t, err)
			require.Equal(t, string(content), string(after))
		})
	}
}

func TestNoteEditTakesTextAtTheCap(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	old := strings.Repeat("x", noteEditMaxChars)
	require.NoError(t, os.WriteFile(r.note, []byte(old+"\n"), 0o644))
	gitIn(t, r.repo, "commit", "-q", "-am", "long")
	updated := strings.Repeat("y", noteEditMaxChars)

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, OldString: old, NewString: updated, Message: strings.Repeat("m", noteEditMaxMessageChars),
	})

	require.False(t, resp.IsError, resp.Content)
	content, err := os.ReadFile(r.note)
	require.NoError(t, err)
	require.Equal(t, updated+"\n", string(content))
}

func withHook(t *testing.T, r notesRepo, name, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a shell script")
	}
	require.NoError(t, os.WriteFile(filepath.Join(r.root, "no-hooks", name), []byte("#!/bin/sh\n"+script+"\n"), 0o755))
}

func TestNoteEditCountsACommitThatLandedBeforeGitTimedOut(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "post-commit", "sleep 30")
	tool := newNoteEditTool(noteEditor{permissions: &recordingPermissions{}, roots: func() []string { return []string{r.root} }, timeout: 3 * time.Second})

	resp := runNoteEditTool(t, tool, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.False(t, resp.IsError, resp.Content)
	head := gitIn(t, r.repo, "rev-parse", "--short", "HEAD")
	require.Equal(t, "Recorded: "+r.note+" ("+head+": Add a line)", resp.Content)
	require.Empty(t, gitIn(t, r.repo, "status", "--porcelain"))
}

func TestNoteEditPutsTheFileBackAndFreesTheRepoWhenGitTimesOut(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "pre-commit", "sleep 30")
	tool := newNoteEditTool(noteEditor{permissions: &recordingPermissions{}, roots: func() []string { return []string{r.root} }, timeout: 3 * time.Second})
	start := time.Now()

	resp := runNoteEditTool(t, tool, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.Less(t, time.Since(start), 20*time.Second, "the hook's sleep holding git's pipes mustn't hold the chief")
	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "put back")
	require.NoFileExists(t, filepath.Join(r.repo, ".git", "index.lock"))
	require.Equal(t, "start", gitIn(t, r.repo, "log", "-1", "--format=%s"))
	require.Empty(t, gitIn(t, r.repo, "status", "--porcelain"))
}

func TestNoteEditLeavesAFileSomeoneElseWroteWhenTheCommitFails(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "pre-commit", "echo '- a lead line' >> notes.md; exit 1")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "left as it is")
	content, err := os.ReadFile(r.note)
	require.NoError(t, err)
	require.Equal(t, "# Notes\n\n- first\n- added\n- a lead line\n", string(content))
}

func TestNoteEditSaysWhenItCantPutTheFileBack(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	t.Cleanup(func() { _ = os.Chmod(r.repo, 0o755) })
	withHook(t, r, "pre-commit", "chmod 555 .; exit 1")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "left edited")
}

func TestNoteEditPutsTheFileBackWhenTheCommitFails(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "pre-commit", "echo hook says no >&2; exit 1")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "hook says no")
	content, err := os.ReadFile(r.note)
	require.NoError(t, err)
	require.Equal(t, "# Notes\n\n- first\n", string(content))
	require.Empty(t, gitIn(t, r.repo, "status", "--porcelain"))
}

func TestNoteEditRefusesWhenTheFileChangesWhileItWaits(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	lead := "# Notes\n\n- first\n- a lead's line\n"
	perms := &recordingPermissions{meanwhile: func() {
		require.NoError(t, os.WriteFile(r.note, []byte(lead), 0o644))
		gitIn(t, r.repo, "commit", "-q", "-am", "lead")
	}}

	resp := runNoteEdit(t, perms, []string{r.root}, NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "changed while waiting")
	content, err := os.ReadFile(r.note)
	require.NoError(t, err)
	require.Equal(t, lead, string(content))
	require.Equal(t, "lead", gitIn(t, r.repo, "log", "-1", "--format=%s"))
}

func TestNoteEditKeepsACommitThatLandedBeforeTheTurnWasCancelled(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	landed := filepath.Join(r.root, "landed")
	withHook(t, r, "post-commit", "touch "+landed+"; sleep 10")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(landed); err == nil {
				cancel()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	resp := runNoteEditToolIn(t, ctx, NewNoteEditTool(&recordingPermissions{}, func() []string { return []string{r.root} }), NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.False(t, resp.IsError, resp.Content)
	require.Equal(t, "Add a line", gitIn(t, r.repo, "log", "-1", "--format=%s"))
	require.Empty(t, gitIn(t, r.repo, "status", "--porcelain"))
}

func TestNoteEditDeletesAStaleLine(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, OldString: "- first\n", Message: "Drop a stale line",
	})

	require.False(t, resp.IsError, resp.Content)
	content, err := os.ReadFile(r.note)
	require.NoError(t, err)
	require.Equal(t, "# Notes\n\n", string(content))
	require.Empty(t, gitIn(t, r.repo, "status", "--porcelain"))
}

func TestNoteEditCommitsOnlyTheNamedFileWhenItsNameIsAGlob(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows file names can't hold *")
	}
	r := newNotesRepo(t)
	glob := filepath.Join(r.repo, "note*.md")
	require.NoError(t, os.WriteFile(glob, []byte("# Glob\n"), 0o644))
	gitIn(t, r.repo, "add", ".")
	gitIn(t, r.repo, "commit", "-q", "-m", "glob")
	require.NoError(t, os.WriteFile(filepath.Join(r.repo, "note-extra.md"), []byte("private\n"), 0o644))
	gitIn(t, r.repo, "add", "note-extra.md")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: glob, NewString: "- added", Message: "Add a line",
	})

	require.False(t, resp.IsError, resp.Content)
	require.Equal(t, "note*.md", gitIn(t, r.repo, "show", "--name-only", "--format=", "HEAD"))
}

func TestNoteEditRefusesWhenThePathPointsElsewhereAfterThePrompt(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	r := newNotesRepo(t)
	twin := filepath.Join(r.repo, "twin.md")
	require.NoError(t, os.WriteFile(twin, []byte("# Notes\n\n- first\n"), 0o644))
	gitIn(t, r.repo, "add", "twin.md")
	gitIn(t, r.repo, "commit", "-q", "-m", "twin")
	perms := &recordingPermissions{meanwhile: func() {
		require.NoError(t, os.Remove(r.note))
		require.NoError(t, os.Symlink(twin, r.note))
	}}

	resp := runNoteEdit(t, perms, []string{r.root}, NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "changed while waiting")
	content, err := os.ReadFile(twin)
	require.NoError(t, err)
	require.Equal(t, "# Notes\n\n- first\n", string(content))
}

func TestNoteEditHooksSeeGlobPathspecsAsGlobs(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	seen := filepath.Join(r.root, "seen")
	withHook(t, r, "pre-commit", "git diff --cached --name-only -- '*.md' > "+seen+"; echo \"locks=$GIT_OPTIONAL_LOCKS\" >> "+seen)

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.False(t, resp.IsError, resp.Content)
	got, err := os.ReadFile(seen)
	require.NoError(t, err)
	require.Equal(t, "notes.md\nlocks=\n", string(got), "the commit's hooks get git's usual pathspecs and locks")
}

func TestNoteEditCountsALandedCommitAHookEditedAfter(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "post-commit", "echo '- hook' >> notes.md; exit 1")
	tool := newNoteEditTool(noteEditor{permissions: &recordingPermissions{}, roots: func() []string { return []string{r.root} }, timeout: 3 * time.Second})

	resp := runNoteEditTool(t, tool, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.False(t, resp.IsError, resp.Content)
	require.Equal(t, "Add a line", gitIn(t, r.repo, "log", "-1", "--format=%s"))
}

func TestNoteEditLeavesTheFileWhenAHookReplacesTheCommit(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "post-commit", "echo '- other' > notes.md; git -c core.hooksPath=/dev/null commit -q --amend -am other; exit 1")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "HEAD no longer holds the edit")
	require.Equal(t, "other", gitIn(t, r.repo, "log", "-1", "--format=%s"))
}

func TestNoteEditReportsGitFailingAsAnErrorNotARefusal(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	tool := newNoteEditTool(noteEditor{permissions: &recordingPermissions{}, roots: func() []string { return []string{r.root} }, timeout: time.Nanosecond})
	input, err := json.Marshal(NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})
	require.NoError(t, err)

	_, err = tool.Run(context.WithValue(t.Context(), SessionIDContextKey, "chief"), fantasy.ToolCall{ID: "call", Name: NoteEditToolName, Input: string(input)})

	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestNoteEditRecordsWithoutAShaWhenHEADCantBeReadBack(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	objects := filepath.Join(r.repo, ".git", "objects")
	t.Cleanup(func() { _ = os.Chmod(objects, 0o755) })
	withHook(t, r, "post-commit", "chmod 000 "+objects)

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.False(t, resp.IsError, resp.Content)
	require.Equal(t, "Recorded: "+r.note+" (Add a line)", resp.Content)
}

func TestNoteEditLeavesAHardLinkElsewhereAlone(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	outside := filepath.Join(t.TempDir(), "linked.md")
	require.NoError(t, os.Link(r.note, outside))

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, NewString: "- added", Message: "Add a line",
	})

	require.False(t, resp.IsError, resp.Content)
	content, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "# Notes\n\n- first\n", string(content))
}

func TestNoteEditRefusesWhenTheBranchChangesWhileItWaits(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	perms := &recordingPermissions{meanwhile: func() { gitIn(t, r.repo, "checkout", "-q", "-b", "elsewhere") }}

	resp := runNoteEdit(t, perms, []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "changed while waiting")
}

func TestNoteEditRefusesAnUncommittedModeChange(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no executable bit")
	}
	r := newNotesRepo(t)
	require.NoError(t, os.Chmod(r.note, 0o755))

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "uncommitted changes")
}

func TestNoteEditSaysWhenACommitDidntStick(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "post-commit", "git reset -q --hard HEAD~1")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "HEAD no longer holds the edit")
	require.NotContains(t, resp.Content, "%!")
}

func TestNoteEditCapsAFailingHooksOutput(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "pre-commit", "head -c 100000 /dev/zero | tr '\\0' x >&2; exit 1")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.True(t, resp.IsError, resp.Content)
	require.Less(t, len(resp.Content), noteEditMaxStderr+1000)
}

func TestNoteEditSaysWhenAHookRemovesTheEmptiedNote(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "post-commit", "git rm -q notes.md && git -c core.hooksPath=/dev/null commit -q --amend -m gone")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{
		FilePath: r.note, OldString: "# Notes\n\n- first\n", Message: "Empty it",
	})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "HEAD no longer holds the edit")
}

func TestNoteEditKeepsHookOutputUpToTheCap(t *testing.T) {
	t.Parallel()
	r := newNotesRepo(t)
	withHook(t, r, "pre-commit", "head -c 2000 /dev/zero | tr '\\0' x >&2; exit 1")

	resp := runNoteEdit(t, &recordingPermissions{}, []string{r.root}, NoteEditParams{FilePath: r.note, NewString: "- added", Message: "Add a line"})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, ": "+strings.Repeat("x", noteEditMaxStderr))
}
