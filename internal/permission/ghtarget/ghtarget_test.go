package ghtarget_test

import (
	"errors"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
	"github.com/stretchr/testify/require"
)

var (
	tally = ghtarget.Repo{Owner: "octocat", Name: "tally"}
	ferry = ghtarget.Repo{Owner: "ferryco", Name: "ferry"}
)

func TestRepos(t *testing.T) {
	t.Parallel()
	forkRemotes := []ghtarget.Remote{
		{Name: "origin", URL: "git@github.com-personal:octocat/tally.git", Resolved: "base"},
		{Name: "upstream", URL: "git@github.com-personal:ferryco/ferry.git"},
	}
	tests := map[string]struct {
		cmd     string
		remotes []ghtarget.Remote
		err     error
		want    []ghtarget.Repo
		wantOK  bool
	}{
		"--repo":                          {cmd: "gh pr edit 309 --repo octocat/tally --title x", want: []ghtarget.Repo{tally}, wantOK: true},
		"--repo=":                         {cmd: "gh pr ready 309 --repo=octocat/tally", want: []ghtarget.Repo{tally}, wantOK: true},
		"-R":                              {cmd: "gh issue comment 4 -R ferryco/ferry --body hi", want: []ghtarget.Repo{ferry}, wantOK: true},
		"-R joined":                       {cmd: "gh issue close 4 -Rferryco/ferry", want: []ghtarget.Repo{ferry}, wantOK: true},
		"host in --repo":                  {cmd: "gh pr edit 1 --repo github.com/octocat/tally", want: []ghtarget.Repo{tally}, wantOK: true},
		"other host in --repo":            {cmd: "gh pr edit 1 --repo ghe.example.com/octocat/tally"},
		"--repo missing its value":        {cmd: "gh pr edit 1 --repo"},
		"quoted --repo":                   {cmd: `gh pr edit 1 --repo "octocat/tally"`, want: []ghtarget.Repo{tally}, wantOK: true},
		"--repo from a variable":          {cmd: "gh pr edit 1 --repo $REPO"},
		"PR URL adds to the current repo": {cmd: "gh pr comment https://github.com/ferryco/ferry/pull/9 --body hi", remotes: forkRemotes, want: []ghtarget.Repo{ferry, tally}, wantOK: true},
		"URL in a body adds to the current repo": {
			cmd:     "gh pr comment 5 --body https://github.com/octocat/tally/pull/1",
			remotes: []ghtarget.Remote{{Name: "origin", URL: "git@github.com:ferryco/ferry.git"}},
			want:    []ghtarget.Repo{tally, ferry}, wantOK: true,
		},
		"URL to another host":          {cmd: "gh pr comment https://example.com/ferryco/ferry/pull/9 --body hi"},
		"URL and --repo":               {cmd: "gh pr comment https://github.com/ferryco/ferry/pull/9 -R octocat/tally", want: []ghtarget.Repo{tally, ferry}, wantOK: true},
		"GH_REPO prefix":               {cmd: "GH_REPO=ferryco/ferry gh pr edit 1", want: []ghtarget.Repo{ferry}, wantOK: true},
		"GH_HOST elsewhere":            {cmd: "GH_HOST=ghe.example.com gh pr edit 1 --repo octocat/tally"},
		"--hostname elsewhere":         {cmd: "gh api --hostname ghe.example.com repos/octocat/tally/issues -f title=x"},
		"--hostname github.com":        {cmd: "gh api --hostname github.com repos/octocat/tally/issues -f title=x", want: []ghtarget.Repo{tally}, wantOK: true},
		"api repos path":               {cmd: "gh api -X PATCH repos/octocat/tally/pulls/3 -f title=x", want: []ghtarget.Repo{tally}, wantOK: true},
		"api leading slash":            {cmd: "gh api /repos/octocat/tally/issues --method POST", want: []ghtarget.Repo{tally}, wantOK: true},
		"api full URL":                 {cmd: "gh api https://api.github.com/repos/ferryco/ferry/issues -f title=x", want: []ghtarget.Repo{ferry}, wantOK: true},
		"api flag value before path":   {cmd: "gh api -H 'Accept: x' -X POST repos/octocat/tally/labels", want: []ghtarget.Repo{tally}, wantOK: true},
		"api placeholders use remotes": {cmd: "gh api repos/{owner}/{repo}/pulls/3 -X PATCH", remotes: forkRemotes, want: []ghtarget.Repo{tally}, wantOK: true},
		"api half placeholder":         {cmd: "gh api repos/{owner}/ferry/pulls/3 -X PATCH", remotes: forkRemotes},
		"api graphql":                  {cmd: "gh api graphql -f query='mutation{x}'", remotes: forkRemotes},
		"api user":                     {cmd: "gh api -X PATCH user -f bio=x", remotes: forkRemotes},
		"set-default remote":           {cmd: "gh pr edit 309 --title x", remotes: forkRemotes, want: []ghtarget.Repo{tally}, wantOK: true},
		"old gh-resolved name": {
			cmd:     "gh pr edit 309",
			remotes: []ghtarget.Remote{{Name: "origin", URL: "https://github.com/octocat/tally.git", Resolved: "ferryco/ferry"}},
			want:    []ghtarget.Repo{ferry}, wantOK: true,
		},
		"only GitHub remote": {
			cmd:     "gh pr edit 309",
			remotes: []ghtarget.Remote{{Name: "origin", URL: "ssh://git@github.com/octocat/tally.git"}, {Name: "mirror", URL: "git@gitlab.com:octocat/tally.git"}},
			want:    []ghtarget.Repo{tally}, wantOK: true,
		},
		"several remotes, none chosen": {
			cmd:     "gh pr edit 309",
			remotes: []ghtarget.Remote{{Name: "origin", URL: "https://github.com/octocat/tally"}, {Name: "upstream", URL: "https://github.com/ferryco/ferry"}},
		},
		"no GitHub remote":      {cmd: "gh pr edit 309", remotes: []ghtarget.Remote{{Name: "origin", URL: "git@gitlab.com:octocat/tally.git"}}},
		"remotes unreadable":    {cmd: "gh pr edit 309", err: errors.New("not a git repository")},
		"not gh":                {cmd: "git push origin main"},
		"gh repo edit":          {cmd: "gh repo edit ferryco/ferry --visibility public", remotes: forkRemotes},
		"gh gist":               {cmd: "gh gist create notes.md", remotes: forkRemotes},
		"bare gh":               {cmd: "gh"},
		"two commands":          {cmd: "gh pr edit 1 --repo octocat/tally; gh pr edit 2 --repo octocat/tally"},
		"unparseable":           {cmd: "gh pr edit 'unterminated"},
		"release with --repo":   {cmd: "gh release create v1 -R octocat/tally", want: []ghtarget.Repo{tally}, wantOK: true},
		"label in current repo": {cmd: "gh label create bug", remotes: forkRemotes, want: []ghtarget.Repo{tally}, wantOK: true},
		"issue URL with .git":   {cmd: "gh issue view https://github.com/octocat/tally.git", remotes: forkRemotes, want: []ghtarget.Repo{tally, tally}, wantOK: true},
		"URL without a repo":    {cmd: "gh pr comment https://github.com/octocat --body hi"},
		"empty owner in --repo": {cmd: "gh pr edit 1 --repo /tally"},
		"--hostname at the end": {cmd: "gh api repos/octocat/tally/issues --hostname"},
		"-R at the end":         {cmd: "gh pr edit 1 -R"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			called := false
			got, ok := ghtarget.Repos(tc.cmd, func() ([]ghtarget.Remote, error) {
				called = true
				return tc.remotes, tc.err
			})
			require.Equal(t, tc.wantOK, ok)
			require.Equal(t, tc.want, got)
			if tc.remotes == nil && tc.err == nil {
				require.False(t, called, "a command that names its repository never reads the remotes")
			}
		})
	}
}
