package apiserver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/stretchr/testify/require"
)

func TestALeadsChangesInNotesReposAreRecordedNotChanges(t *testing.T) {
	notes, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	f := branchfixture.New(t)
	f.Config.Config().Options.NotesRoots = []string{notes}
	c := New(f.Context, f.Workspace, "test-build").changes
	code := api.LeadChange{Repo: "/src/tally", Worktree: "/src/tally"}
	topic := api.LeadChange{Repo: filepath.Join(notes, "ferry"), Worktree: filepath.Join(notes, "ferry")}
	c.seed("lead", changesEntry{finishedAt: 5, changes: []api.LeadChange{code, topic}})

	l := api.Lead{SessionID: "lead", FinishedAt: 5}
	c.attach(&l)

	require.Equal(t, []api.LeadChange{code}, l.Changes)
	require.Equal(t, []api.LeadChange{topic}, l.Recorded)
}

func TestWithoutNotesRootsEveryChangeIsAChange(t *testing.T) {
	f := branchfixture.New(t)
	c := New(f.Context, f.Workspace, "test-build").changes
	code := api.LeadChange{Repo: "/src/tally", Worktree: "/src/tally"}
	c.seed("lead", changesEntry{finishedAt: 5, changes: []api.LeadChange{code}})

	l := api.Lead{SessionID: "lead", FinishedAt: 5}
	c.attach(&l)

	require.Equal(t, []api.LeadChange{code}, l.Changes)
	require.Empty(t, l.Recorded)
}

func TestARepoIsNotesAtOrUnderARootOnly(t *testing.T) {
	t.Parallel()
	root := filepath.FromSlash("/n/notes")
	tests := map[string]struct {
		path string
		want bool
	}{
		"the root itself":               {path: root, want: true},
		"a repo under it":               {path: filepath.Join(root, "ferry"), want: true},
		"a repo deep under it":          {path: filepath.Join(root, "a", "ferry"), want: true},
		"a folder whose name starts ..": {path: filepath.Join(root, "..ferry"), want: true},
		"a sibling sharing its prefix":  {path: filepath.FromSlash("/n/notes-old"), want: false},
		"its parent":                    {path: filepath.FromSlash("/n"), want: false},
		"a sibling":                     {path: filepath.FromSlash("/n/tally"), want: false},
		"no path":                       {path: "", want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, underAny(tc.path, []string{root}))
		})
	}
}

func TestALinkedWorktreeOfANotesRepoIsNotes(t *testing.T) {
	t.Parallel()
	root := filepath.FromSlash("/n/notes")
	byRepo := api.LeadChange{Repo: filepath.Join(root, "ferry"), Worktree: filepath.FromSlash("/wt/ferry/fix")}
	byWorktree := api.LeadChange{Repo: filepath.FromSlash("/src/tally"), Worktree: filepath.Join(root, "tally")}
	code := api.LeadChange{Repo: filepath.FromSlash("/src/tally"), Worktree: filepath.FromSlash("/wt/tally/fix")}

	gotCode, gotRecorded := splitRecorded([]api.LeadChange{byRepo, code, byWorktree}, []string{root})

	require.Equal(t, []api.LeadChange{code}, gotCode)
	require.Equal(t, []api.LeadChange{byRepo, byWorktree}, gotRecorded)
}

func TestNotesRootsAreAbsoluteWithHomeAndSymlinksResolved(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	real := filepath.Join(dir, "real")
	require.NoError(t, os.Mkdir(real, 0o755))
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(real, link))
	missing := filepath.Join(dir, "missing") + string(filepath.Separator)
	cfg := &config.Config{Options: &config.Options{NotesRoots: []string{link, "notes", "~/notes-for-a-test", missing}}}

	got := notesRoots(cfg)

	require.Equal(t, []string{real, filepath.Join(home.Dir(), "notes-for-a-test"), filepath.Join(dir, "missing")}, got)
}

func TestNoOptionsMeanNoNotesRoots(t *testing.T) {
	t.Parallel()
	require.Empty(t, notesRoots(nil))
	require.Empty(t, notesRoots(&config.Config{}))
}
