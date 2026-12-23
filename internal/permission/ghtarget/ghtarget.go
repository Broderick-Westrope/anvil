// Package ghtarget works out which GitHub repositories a gh command writes
// to, so permission rules can treat the user's own repositories apart from
// everyone else's. It answers only for commands whose target it can read
// from the command alone, and gives up on anything else.
package ghtarget

import (
	"os"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/permission/segment"
	"mvdan.cc/sh/v3/syntax"
)

// Repo is a GitHub repository.
type Repo struct {
	Owner string
	Name  string
}

// verbs are the gh commands this answers for, each writing only to the
// repository --repo names. Others, such as gh issue transfer or gh issue
// develop --branch-repo, can write to a second repository.
var verbs = map[string]map[string]bool{
	"pr":    {"edit": true, "ready": true, "comment": true, "review": true, "close": true, "reopen": true},
	"issue": {"create": true, "edit": true, "comment": true, "close": true, "reopen": true},
}

// apiPaths are the endpoint shapes under repos/OWNER/REPO/ a gh api call
// may write to: a new or existing issue or pull request, its comments, reviews and
// labels, or one comment. Not merging, updating a branch, settings,
// collaborators or the repository itself.
var apiPaths = []string{
	"issues", "issues/N", "issues/N/comments", "issues/N/labels", "issues/comments/N",
	"pulls", "pulls/N", "pulls/N/comments", "pulls/N/reviews", "pulls/comments/N",
}

// Repos returns the repositories cmd, a whole shell command, writes to. ok
// is false unless cmd is one plain gh call, with no chain, pipe,
// redirection, environment prefix or expansion, that is a gh pr or gh issue
// write naming its repository with --repo or -R, or a gh api call to an
// issue or pull request under repos/OWNER/REPO. A github.com URL argument
// adds its repository too, since a URL that picks the pull request can't be
// told from one in --body.
func Repos(cmd string) (repos []Repo, ok bool) {
	if host := os.Getenv("GH_HOST"); host != "" && host != "github.com" {
		return nil, false
	}
	args, ok := plainCall(cmd)
	if !ok || len(args) < 3 || args[0] != "gh" {
		return nil, false
	}
	if args[1] == "api" {
		return apiRepos(args[2:])
	}
	if !verbs[args[1]][args[2]] {
		return nil, false
	}
	return verbRepos(args[3:])
}

// plainCall returns the words of cmd when it is a single simple command
// whose every word is literal text.
func plainCall(cmd string) ([]string, bool) {
	file, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil || len(file.Stmts) != 1 {
		return nil, false
	}
	stmt := file.Stmts[0]
	if stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) > 0 {
		return nil, false
	}
	call, isCall := stmt.Cmd.(*syntax.CallExpr)
	if !isCall || len(call.Assigns) > 0 {
		return nil, false
	}
	args := make([]string, 0, len(call.Args))
	for _, word := range call.Args {
		arg, static := segment.StaticWord(word)
		if !static || expands(word) {
			return nil, false
		}
		args = append(args, arg)
	}
	return args, true
}

// expands reports whether the shell would still expand word: unquoted
// braces, globs or a leading tilde, which StaticWord keeps as written.
func expands(word *syntax.Word) bool {
	for i, part := range word.Parts {
		lit, ok := part.(*syntax.Lit)
		if !ok {
			continue
		}
		if strings.ContainsAny(lit.Value, "{}*?[") || i == 0 && strings.HasPrefix(lit.Value, "~") {
			return true
		}
	}
	return false
}

// refusedFlags write somewhere this doesn't follow: issue relationships
// that take another repository's issue, and file contents posted unseen.
var refusedFlags = []string{
	"--parent", "--add-sub-issue", "--remove-sub-issue", "--add-blocked-by",
	"--remove-blocked-by", "--add-blocking", "--remove-blocking", "--body-file", "-F",
}

// refused reports whether arg is a flag in refusedFlags, the attached form
// -Fx, or the end of flags, after which gh reads --repo as an argument.
func refused(arg string) bool {
	flag, _, _ := strings.Cut(arg, "=")
	return slices.Contains(refusedFlags, flag) || strings.HasPrefix(arg, "-F") || arg == "--"
}

// verbRepos reads the repositories a gh pr or issue write's arguments name.
// It needs --repo or -R: without it gh picks a repository from the
// directory's git remotes, which the command alone can't show.
func verbRepos(args []string) ([]Repo, bool) {
	var repos []Repo
	named := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if refused(arg) {
			return nil, false
		}
		value, isRepoFlag, ok := repoFlag(arg)
		if !ok {
			return nil, false
		}
		if isRepoFlag {
			if i > 0 && mayTakeValue(args[i-1]) {
				// gh may read this as the previous flag's value, as in
				// --body --repo=x, and act on the directory's repository.
				return nil, false
			}
			if value == "" {
				i++
				if i == len(args) {
					return nil, false
				}
				value = args[i]
			}
			repo, ok := parseRepo(value)
			if !ok {
				return nil, false
			}
			repos = append(repos, repo)
			named = true
			continue
		}
		if strings.Contains(arg, "://") || strings.Contains(strings.ToLower(arg), "http") {
			repo, ok := urlRepo(arg)
			if !ok {
				return nil, false
			}
			if repo != (Repo{}) {
				repos = append(repos, repo)
			}
		}
	}
	return repos, named
}

// repoFlag reads arg as gh's --repo flag the way gh's flag parser would:
// --repo, --repo=VALUE, -R, -RVALUE or -R=VALUE. value is empty when the
// value is the next argument. ok is false for a cluster of short flags
// that includes R, such as -sR, whose value this won't guess at.
func repoFlag(arg string) (value string, isRepoFlag, ok bool) {
	switch {
	case arg == "--repo" || arg == "-R":
		return "", true, true
	case strings.HasPrefix(arg, "--repo="):
		return strings.TrimPrefix(arg, "--repo="), true, true
	case strings.HasPrefix(arg, "-R"):
		return strings.TrimPrefix(arg[2:], "="), true, true
	case shortCluster(arg) && strings.Contains(arg, "R"):
		return "", false, false
	}
	return "", false, true
}

// shortCluster reports whether arg is several short flags written as one,
// such as -sR, where the last may take the next argument as its value.
func shortCluster(arg string) bool {
	return len(arg) > 2 && arg[0] == '-' && arg[1] != '-'
}

// mayTakeValue reports whether arg is a flag that, for all this knows,
// takes the next argument as its value.
func mayTakeValue(arg string) bool {
	return strings.HasPrefix(arg, "-") && !strings.Contains(arg, "=")
}

// apiValueFlags are the gh api flags that take a value, so the endpoint is
// the only argument that is neither a flag nor one of their values.
var apiValueFlags = map[string]bool{
	"-X": true, "--method": true, "-H": true, "--header": true,
	"-f": true, "--raw-field": true, "-F": true, "--field": true,
	"--input": true, "-q": true, "--jq": true, "-t": true, "--template": true,
	"-p": true, "--preview": true, "--cache": true, "--hostname": true,
}

// apiRepos reads the repository a gh api call's arguments write to.
func apiRepos(args []string) ([]Repo, bool) {
	var endpoints []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag, value, hasValue := strings.Cut(arg, "=")
		switch {
		case flag == "--input":
			// The request body comes from a file nobody sees.
			return nil, false
		case apiValueFlags[flag]:
			if !hasValue {
				i++
				if i == len(args) {
					return nil, false
				}
				value = args[i]
			}
			if (flag == "-F" || flag == "--field") && strings.Contains(value, "=@") {
				return nil, false
			}
			if flag == "--hostname" && value != "github.com" {
				return nil, false
			}
		case shortCluster(arg):
			// A cluster such as -iH hides which flag takes a value.
			return nil, false
		case strings.HasPrefix(arg, "-"):
		default:
			endpoints = append(endpoints, arg)
		}
	}
	if len(endpoints) != 1 {
		return nil, false
	}
	repo, ok := apiRepo(endpoints[0])
	if !ok {
		return nil, false
	}
	return []Repo{repo}, true
}

// apiRepo returns the repository an endpoint under
// repos/OWNER/REPO/{issues,pulls}/ is in.
func apiRepo(endpoint string) (Repo, bool) {
	endpoint = strings.TrimPrefix(endpoint, "https://api.github.com")
	if strings.Contains(endpoint, "..") || strings.ContainsAny(endpoint, "%?#{}\\") {
		return Repo{}, false
	}
	parts := strings.Split(strings.TrimPrefix(endpoint, "/"), "/")
	if len(parts) < 4 || parts[0] != "repos" || !slices.Contains(apiPaths, pathShape(parts[3:])) {
		return Repo{}, false
	}
	return parseRepo(parts[1] + "/" + parts[2])
}

// pathShape writes an endpoint's parts with each number as N.
func pathShape(parts []string) string {
	shape := make([]string, len(parts))
	for i, part := range parts {
		shape[i] = part
		if part != "" && strings.Trim(part, "0123456789") == "" {
			shape[i] = "N"
		}
	}
	return strings.Join(shape, "/")
}

// urlRepo reads an argument that may hold a URL. gh takes a pull request
// or issue URL in place of a number, and that URL's repository wins over
// --repo. A zero Repo with ok is an argument that only mentions http, such
// as body text; ok is false for anything holding a URL that isn't exactly a
// github.com repository URL, such as --flag=URL or another host.
func urlRepo(arg string) (Repo, bool) {
	lower := strings.ToLower(arg)
	if !strings.Contains(lower, "://") {
		return Repo{}, !strings.Contains(lower, "http:") && !strings.Contains(lower, "https:")
	}
	rest, found := strings.CutPrefix(lower, "https://")
	if !found {
		rest, found = strings.CutPrefix(lower, "http://")
	}
	if !found {
		return Repo{}, false
	}
	host, path, _ := strings.Cut(rest, "/")
	if host != "github.com" && host != "www.github.com" {
		return Repo{}, false
	}
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return Repo{}, false
	}
	return parseRepo(parts[0] + "/" + strings.TrimSuffix(parts[1], ".git"))
}

// parseRepo reads gh's OWNER/REPO or github.com/OWNER/REPO.
func parseRepo(s string) (Repo, bool) {
	parts := strings.Split(s, "/")
	if len(parts) == 3 {
		if parts[0] != "github.com" {
			return Repo{}, false
		}
		parts = parts[1:]
	}
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return Repo{}, false
	}
	return Repo{Owner: parts[0], Name: parts[1]}, true
}
