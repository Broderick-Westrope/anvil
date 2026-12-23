package ghtarget_test

import (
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
	tests := map[string]struct {
		cmd    string
		want   []ghtarget.Repo
		wantOK bool
	}{
		"--repo":                    {cmd: "gh pr edit 309 --repo octocat/tally --title x", want: []ghtarget.Repo{tally}, wantOK: true},
		"--repo=":                   {cmd: "gh pr ready 309 --repo=octocat/tally", want: []ghtarget.Repo{tally}, wantOK: true},
		"-R":                        {cmd: "gh issue comment 4 -R ferryco/ferry --body hi", want: []ghtarget.Repo{ferry}, wantOK: true},
		"-R joined":                 {cmd: "gh issue close 4 -Rferryco/ferry", want: []ghtarget.Repo{ferry}, wantOK: true},
		"-R=":                       {cmd: "gh issue close 4 -R=ferryco/ferry", want: []ghtarget.Repo{ferry}, wantOK: true},
		"host in --repo":            {cmd: "gh pr edit 1 --repo github.com/octocat/tally", want: []ghtarget.Repo{tally}, wantOK: true},
		"two --repo":                {cmd: "gh pr edit 1 -R octocat/tally -R ferryco/ferry", want: []ghtarget.Repo{tally, ferry}, wantOK: true},
		"other host in --repo":      {cmd: "gh pr edit 1 --repo ghe.example.com/octocat/tally"},
		"--repo missing its value":  {cmd: "gh pr edit 1 --repo"},
		"bad --repo value":          {cmd: "gh pr edit 1 --repo tally"},
		"quoted --repo":             {cmd: `gh pr edit 1 --repo "octocat/tally"`, want: []ghtarget.Repo{tally}, wantOK: true},
		"--repo from a variable":    {cmd: "gh pr edit 1 --repo $REPO"},
		"no --repo":                 {cmd: "gh pr edit 1 --title x"},
		"URL adds its repo":         {cmd: "gh pr comment https://github.com/ferryco/ferry/pull/9 -R octocat/tally", want: []ghtarget.Repo{ferry, tally}, wantOK: true},
		"URL alone":                 {cmd: "gh pr comment https://github.com/ferryco/ferry/pull/9 --body hi"},
		"URL to another host":       {cmd: "gh pr comment https://example.com/x/y -R octocat/tally"},
		"URL without a repo":        {cmd: "gh pr comment https://github.com/octocat -R octocat/tally"},
		"http URL with .git":        {cmd: "gh pr comment http://github.com/octocat/tally.git -R octocat/tally", want: []ghtarget.Repo{tally, tally}, wantOK: true},
		"plain positional":          {cmd: "gh pr comment 5 -R octocat/tally --body hello", want: []ghtarget.Repo{tally}, wantOK: true},
		"short-flag cluster with R": {cmd: "gh pr comment 1 -eR ferryco/ferry --repo octocat/tally"},
		"--repo as a flag's value":  {cmd: "gh pr comment 1 --body --repo=octocat/tally"},
		"-R after a bool flag":      {cmd: "gh pr ready 1 --undo -R octocat/tally"},
		"-R after a flag=value":     {cmd: "gh pr edit 1 --title=x -R octocat/tally", want: []ghtarget.Repo{tally}, wantOK: true},
		"env prefix":                {cmd: "GH_REPO=ferryco/ferry gh pr edit 1 -R octocat/tally"},
		"chain":                     {cmd: "cd ../ferry && gh pr edit 1 -R octocat/tally"},
		"pipe":                      {cmd: "echo x | gh pr edit 1 -R octocat/tally"},
		"redirect":                  {cmd: "gh pr edit 1 -R octocat/tally > out"},
		"background":                {cmd: "gh pr edit 1 -R octocat/tally &"},
		"negated":                   {cmd: "! gh pr edit 1 -R octocat/tally"},
		"subshell":                  {cmd: "(gh pr edit 1 -R octocat/tally)"},
		"unparseable":               {cmd: "gh pr edit 'unterminated"},
		"not gh":                    {cmd: "git push origin main"},
		"bare gh":                   {cmd: "gh pr"},
		"verb not listed":           {cmd: "gh issue transfer 1 ferryco/ferry -R octocat/tally"},
		"command not listed":        {cmd: "gh repo delete octocat/tally"},
		"api":                       {cmd: "gh api -X PATCH repos/octocat/tally/pulls/3 -f title=x", want: []ghtarget.Repo{tally}, wantOK: true},
		"api leading slash":         {cmd: "gh api /repos/octocat/tally/issues/3/comments --method POST", want: []ghtarget.Repo{tally}, wantOK: true},
		"api full URL":              {cmd: "gh api https://api.github.com/repos/ferryco/ferry/issues -f title=x", want: []ghtarget.Repo{ferry}, wantOK: true},
		"api value flags":           {cmd: "gh api -H 'Accept: x' -X=POST --jq .id repos/octocat/tally/pulls/1/reviews", want: []ghtarget.Repo{tally}, wantOK: true},
		"api --hostname github.com": {cmd: "gh api --hostname github.com repos/octocat/tally/issues", want: []ghtarget.Repo{tally}, wantOK: true},
		"api --hostname elsewhere":  {cmd: "gh api --hostname ghe.example.com repos/octocat/tally/issues"},
		"api value flag at the end": {cmd: "gh api repos/octocat/tally/issues -f"},
		"api flag cluster":          {cmd: "gh api -iH repos/octocat/tally/issues repos/ferryco/ferry/issues"},
		"api two endpoints":         {cmd: "gh api repos/octocat/tally/issues repos/ferryco/ferry/issues"},
		"api no endpoint":           {cmd: "gh api -X POST"},
		"api bool flag":             {cmd: "gh api --paginate repos/octocat/tally/issues", want: []ghtarget.Repo{tally}, wantOK: true},
		"api repo itself":           {cmd: "gh api -X DELETE repos/octocat/tally"},
		"api settings":              {cmd: "gh api -X PATCH repos/octocat/tally/collaborators/x"},
		"api dot-dot":               {cmd: "gh api repos/octocat/tally/../../ferryco/ferry/issues"},
		"api encoded":               {cmd: "gh api repos/octocat/tally/issues%2F..%2F"},
		"api placeholders":          {cmd: "gh api repos/{owner}/{repo}/issues"},
		"api double slash":          {cmd: "gh api repos//tally/issues"},
		"api graphql":               {cmd: "gh api graphql -f query='mutation{x}'"},
		"brace expansion":           {cmd: "gh pr comment 9 -R octocat/tally {-R,ferryco/ferry} -b hi"},
		"brace in --repo":           {cmd: "gh pr edit 9 -R octocat/tally --title x {,--repo=ferryco/ferry}"},
		"glob":                      {cmd: "gh pr comment 9 -R octocat/tally -b hi [-]R ferryco/ferry"},
		"star":                      {cmd: "gh pr comment 9 -R octocat/tally -b *"},
		"tilde":                     {cmd: "gh pr comment 9 -R octocat/tally -b ~"},
		"quoted braces are text":    {cmd: "gh pr comment 9 -R octocat/tally -b '{a,b} *'", want: []ghtarget.Repo{tally}, wantOK: true},
		"uppercase URL scheme":      {cmd: "gh pr comment HTTPS://github.com/ferryco/ferry/pull/9 -R octocat/tally -b hi", want: []ghtarget.Repo{ferry, tally}, wantOK: true},
		"uppercase own URL":         {cmd: "gh pr comment HTTPS://GitHub.com/octocat/tally/pull/9 -R octocat/tally", want: []ghtarget.Repo{tally, tally}, wantOK: true},
		"URL in --flag=":            {cmd: "gh issue edit 4 -R octocat/tally --body=https://github.com/octocat/tally"},
		"--parent":                  {cmd: "gh issue edit 4 -R octocat/tally --parent 1"},
		"--add-blocked-by":          {cmd: "gh issue edit 4 -R octocat/tally --add-blocked-by=2"},
		"--body-file":               {cmd: "gh pr comment 4 -R octocat/tally --body-file notes.md"},
		"-F body file":              {cmd: "gh pr comment 4 -R octocat/tally -F notes.md"},
		"body mentions http":        {cmd: "gh pr comment 4 -R octocat/tally -b 'see http: docs'"},
		"body says http word":       {cmd: "gh pr comment 4 -R octocat/tally -b httpd", want: []ghtarget.Repo{tally}, wantOK: true},
		"api merge":                 {cmd: "gh api -X PUT repos/octocat/tally/pulls/3/merge"},
		"api update-branch":         {cmd: "gh api -X PUT repos/octocat/tally/pulls/3/update-branch"},
		"api comment by id":         {cmd: "gh api -X PATCH repos/octocat/tally/issues/comments/77 -f body=x", want: []ghtarget.Repo{tally}, wantOK: true},
		"api review":                {cmd: "gh api -X POST repos/octocat/tally/pulls/3/reviews -f event=COMMENT", want: []ghtarget.Repo{tally}, wantOK: true},
		"api --input":               {cmd: "gh api -X POST repos/octocat/tally/issues --input body.json"},
		"api -F file":               {cmd: "gh api repos/octocat/tally/issues -F body=@notes.md"},
		"api -F value":              {cmd: "gh api repos/octocat/tally/issues -F title=x", want: []ghtarget.Repo{tally}, wantOK: true},
		"api bare endpoint":         {cmd: "gh api repos/octocat/tally/issues", want: []ghtarget.Repo{tally}, wantOK: true},
		"two statements":            {cmd: "gh pr edit 1 -R octocat/tally; gh pr edit 2 -R octocat/tally"},
		"glob after quotes":         {cmd: `gh pr comment 9 -R octocat/tally -b "x"*`},
		"-R first":                  {cmd: "gh pr edit -R octocat/tally 3", want: []ghtarget.Repo{tally}, wantOK: true},
		"short bool flag after -R":  {cmd: "gh pr review 1 -R octocat/tally -a", want: []ghtarget.Repo{tally}, wantOK: true},
		"api --field file":          {cmd: "gh api repos/octocat/tally/issues --field body=@notes.md"},
		"api short bool flag":       {cmd: "gh api -i repos/octocat/tally/issues", want: []ghtarget.Repo{tally}, wantOK: true},
		"api query string":          {cmd: "gh api repos/octocat/tally/issues?state=open"},
		"api not under repos":       {cmd: "gh api users/octocat/tally/issues"},
		"cluster without R":         {cmd: "gh pr review 1 -R octocat/tally -ac", want: []ghtarget.Repo{tally}, wantOK: true},
		"word with R":               {cmd: "gh pr comment 1 -R octocat/tally -b README", want: []ghtarget.Repo{tally}, wantOK: true},
		"-F joined":                 {cmd: "gh pr comment 4 -R octocat/tally -Fnotes.md"},
		"end of flags":              {cmd: "gh issue edit -- 5 --repo=octocat/tally"},
		"api encoded owner":         {cmd: "gh api repos/octo%63at/tally/issues"},
		"api empty owner":           {cmd: "gh api repos/ /tally/issues"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := ghtarget.Repos(tc.cmd)
			require.Equal(t, tc.wantOK, ok)
			if tc.wantOK {
				require.Equal(t, tc.want, got)
			}
		})
	}
}

func TestReposRefusesAnotherGHHost(t *testing.T) {
	t.Setenv("GH_HOST", "ghe.example.com")
	_, ok := ghtarget.Repos("gh pr edit 1 -R octocat/tally")
	require.False(t, ok)
	t.Setenv("GH_HOST", "github.com")
	_, ok = ghtarget.Repos("gh pr edit 1 -R octocat/tally")
	require.True(t, ok)
}
