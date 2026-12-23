package ghtarget_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/permission/ghtarget"
	"github.com/stretchr/testify/require"
)

var (
	tally   = ghtarget.Repo{Owner: "octocat", Name: "tally"}
	tallyGH = ghtarget.Repo{Host: "github.com", Owner: "octocat", Name: "tally"}
	ferry   = ghtarget.Repo{Owner: "ferryco", Name: "ferry"}
	ferryGH = ghtarget.Repo{Host: "github.com", Owner: "ferryco", Name: "ferry"}
)

func TestRepos(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		cmd  string
		want []ghtarget.Repo // nil: not answered for.
	}{
		"--repo":                     {cmd: "gh pr edit 309 --repo octocat/tally --title x", want: []ghtarget.Repo{tally}},
		"--repo=":                    {cmd: "gh pr ready 309 --repo=octocat/tally", want: []ghtarget.Repo{tally}},
		"-R":                         {cmd: "gh issue comment 4 -R ferryco/ferry --body hi", want: []ghtarget.Repo{ferry}},
		"-R joined":                  {cmd: "gh issue close 4 -Rferryco/ferry", want: []ghtarget.Repo{ferry}},
		"-R=":                        {cmd: "gh issue close 4 -R=ferryco/ferry", want: []ghtarget.Repo{ferry}},
		"-R first":                   {cmd: "gh pr edit -R octocat/tally 3", want: []ghtarget.Repo{tally}},
		"host in --repo":             {cmd: "gh pr edit 1 --repo github.com/octocat/tally", want: []ghtarget.Repo{tallyGH}},
		"two --repo":                 {cmd: "gh pr edit 1 -R octocat/tally --repo ferryco/ferry", want: []ghtarget.Repo{ferry, tally}},
		"other host in --repo":       {cmd: "gh pr edit 1 --repo ghe.example.com/octocat/tally"},
		"--repo missing its value":   {cmd: "gh pr edit 1 --repo"},
		"-R missing its value":       {cmd: "gh pr edit 1 -R"},
		"empty --repo=":              {cmd: "gh pr comment --repo= octocat/tally -b hi"},
		"empty -R=":                  {cmd: "gh pr comment -R= octocat/tally -b hi"},
		"bad --repo value":           {cmd: "gh pr edit 1 --repo tally"},
		"quoted --repo":              {cmd: `gh pr edit 1 --repo "octocat/tally"`, want: []ghtarget.Repo{tally}},
		"--repo from a variable":     {cmd: "gh pr edit 1 --repo $REPO"},
		"no --repo":                  {cmd: "gh pr edit 1 --title x"},
		"URL selector adds its repo": {cmd: "gh pr comment https://github.com/ferryco/ferry/pull/9 -R octocat/tally", want: []ghtarget.Repo{tally, ferryGH}},
		"uppercase URL selector":     {cmd: "gh pr comment HTTPS://GitHub.com/ferryco/ferry/pull/9 -R octocat/tally -b hi", want: []ghtarget.Repo{tally, ferryGH}},
		"URL to another host":        {cmd: "gh pr comment https://example.com/x/y -R octocat/tally"},
		"URL without a repo":         {cmd: "gh pr comment https://github.com/octocat -R octocat/tally"},
		"selector mentioning http":   {cmd: "gh pr comment http-fix -R octocat/tally"},
		"URL with .git":              {cmd: "gh issue comment http://github.com/octocat/tally.git -R octocat/tally", want: []ghtarget.Repo{tally, tallyGH}},
		"URL in a body is text":      {cmd: "gh pr comment 5 -R octocat/tally --body https://github.com/ferryco/ferry/pull/1", want: []ghtarget.Repo{tally}},
		"dash and a selector":        {cmd: "gh pr comment - 5 -R octocat/tally"},
		"two selectors":              {cmd: "gh pr comment 5 6 -R octocat/tally"},
		"issue create takes none":    {cmd: "gh issue create -R octocat/tally 5"},
		"issue create":               {cmd: "gh issue create -R octocat/tally -t x -b y -l bug", want: []ghtarget.Repo{tally}},
		"bool cluster":               {cmd: "gh pr review 1 -R octocat/tally -ac", want: []ghtarget.Repo{tally}},
		"cluster ending in R":        {cmd: "gh pr review 1 -aR octocat/tally", want: []ghtarget.Repo{tally}},
		"cluster with -R value":      {cmd: "gh pr review 1 -aRferryco/ferry", want: []ghtarget.Repo{ferry}},
		"cluster with unknown flag":  {cmd: "gh pr comment 1 -eR ferryco/ferry"},
		"bool flag given a value":    {cmd: "gh pr ready 1 --undo=true -R octocat/tally"},
		"bool flag before -R":        {cmd: "gh pr ready 1 --undo -R octocat/tally", want: []ghtarget.Repo{tally}},
		"--repo as a flag's value":   {cmd: "gh pr comment 1 --body --repo=octocat/tally"},
		"-R as a flag's value":       {cmd: "gh pr comment 1 -b -R octocat/tally"},
		"value flag at the end":      {cmd: "gh pr comment 1 -R octocat/tally -b"},
		"--title=":                   {cmd: "gh pr edit 1 --title=x -R octocat/tally", want: []ghtarget.Repo{tally}},
		"unknown flag":               {cmd: "gh pr comment 1 -R octocat/tally --attach shot.png"},
		"--body-file":                {cmd: "gh pr comment 4 -R octocat/tally --body-file notes.md"},
		"-F":                         {cmd: "gh pr comment 4 -R octocat/tally -Fnotes.md"},
		"issue link":                 {cmd: "gh issue create -R octocat/tally -t x --blocking https://github.com/ferryco/ferry/issues/2"},
		"--parent":                   {cmd: "gh issue edit 4 -R octocat/tally --parent 1"},
		"delete branch":              {cmd: "gh pr close 4 -R octocat/tally -d"},
		"end of flags":               {cmd: "gh issue edit -- 5 --repo=octocat/tally"},
		"env prefix":                 {cmd: "GH_REPO=ferryco/ferry gh pr edit 1 -R octocat/tally"},
		"chain":                      {cmd: "cd ../ferry && gh pr edit 1 -R octocat/tally"},
		"two statements":             {cmd: "gh pr edit 1 -R octocat/tally; gh pr edit 2 -R octocat/tally"},
		"pipe":                       {cmd: "echo x | gh pr edit 1 -R octocat/tally"},
		"redirect":                   {cmd: "gh pr edit 1 -R octocat/tally > out"},
		"background":                 {cmd: "gh pr edit 1 -R octocat/tally &"},
		"negated":                    {cmd: "! gh pr edit 1 -R octocat/tally"},
		"subshell":                   {cmd: "(gh pr edit 1 -R octocat/tally)"},
		"unparseable":                {cmd: "gh pr edit 'unterminated"},
		"brace expansion":            {cmd: "gh pr comment 9 -R octocat/tally {-R,ferryco/ferry} -b hi"},
		"glob":                       {cmd: "gh pr comment 9 -R octocat/tally -b hi [-]R ferryco/ferry"},
		"glob after quotes":          {cmd: `gh pr comment 9 -R octocat/tally -b "x"*`},
		"tilde":                      {cmd: "gh pr comment 9 -R octocat/tally -b ~"},
		"quoted braces are text":     {cmd: "gh pr comment 9 -R octocat/tally -b '{a,b} *'", want: []ghtarget.Repo{tally}},
		"not gh":                     {cmd: "git push origin main"},
		"too short":                  {cmd: "gh pr"},
		"verb not listed":            {cmd: "gh issue transfer 1 ferryco/ferry -R octocat/tally"},
		"command not listed":         {cmd: "gh repo delete octocat/tally"},
		"api":                        {cmd: "gh api -X PATCH repos/octocat/tally/pulls/3 -f title=x", want: []ghtarget.Repo{tally}},
		"api bare endpoint":          {cmd: "gh api repos/octocat/tally/issues", want: []ghtarget.Repo{tally}},
		"api leading slash":          {cmd: "gh api /repos/octocat/tally/issues/3/comments --method POST", want: []ghtarget.Repo{tally}},
		"api full URL":               {cmd: "gh api https://api.github.com/repos/ferryco/ferry/issues -f title=x", want: []ghtarget.Repo{ferryGH}},
		"api clustered flags":        {cmd: "gh api -iH 'Accept: x' -X=POST --jq .id repos/octocat/tally/pulls/1/reviews", want: []ghtarget.Repo{tally}},
		"api --hostname github.com":  {cmd: "gh api --hostname github.com repos/octocat/tally/issues", want: []ghtarget.Repo{tallyGH}},
		"api --hostname elsewhere":   {cmd: "gh api --hostname ghe.example.com repos/octocat/tally/issues"},
		"api value flag at the end":  {cmd: "gh api repos/octocat/tally/issues -f"},
		"api two endpoints":          {cmd: "gh api repos/octocat/tally/issues repos/ferryco/ferry/issues"},
		"api no endpoint":            {cmd: "gh api -X POST"},
		"api bool flag":              {cmd: "gh api --paginate repos/octocat/tally/issues", want: []ghtarget.Repo{tally}},
		"api unknown flag":           {cmd: "gh api --input body.json repos/octocat/tally/issues"},
		"api -F file":                {cmd: "gh api repos/octocat/tally/issues -F body=@notes.md"},
		"api --field file":           {cmd: "gh api repos/octocat/tally/issues --field body=@notes.md"},
		"api -F value":               {cmd: "gh api repos/octocat/tally/issues -F title=x", want: []ghtarget.Repo{tally}},
		"api merge":                  {cmd: "gh api -X PUT repos/octocat/tally/pulls/3/merge"},
		"api update-branch":          {cmd: "gh api -X PUT repos/octocat/tally/pulls/3/update-branch"},
		"api comment by id":          {cmd: "gh api -X PATCH repos/octocat/tally/issues/comments/77 -f body=x", want: []ghtarget.Repo{tally}},
		"api repo itself":            {cmd: "gh api -X DELETE repos/octocat/tally"},
		"api settings":               {cmd: "gh api -X PATCH repos/octocat/tally/collaborators/x"},
		"api dot-dot":                {cmd: "gh api repos/octocat/tally/../../ferryco/ferry/issues"},
		"api encoded owner":          {cmd: "gh api repos/octo%63at/tally/issues"},
		"api placeholders":           {cmd: "gh api repos/{owner}/{repo}/issues"},
		"api query string":           {cmd: "gh api repos/octocat/tally/issues?state=open"},
		"api not under repos":        {cmd: "gh api users/octocat/tally/issues"},
		"api graphql":                {cmd: "gh api graphql -f query='mutation{x}'"},
		"api branch placeholder":     {cmd: "gh api repos/octocat/:branch/issues -X DELETE"},
		"api literal N":              {cmd: "gh api repos/octocat/tally/issues/N"},
		"api host run into the path": {cmd: "gh api https://api.github.comrepos/octocat/tally/issues"},
		"api empty owner":            {cmd: "gh api repos//tally/issues"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := ghtarget.Repos(tc.cmd)
			require.Equal(t, tc.want != nil, ok)
			if ok {
				require.ElementsMatch(t, tc.want, got)
			}
		})
	}
}
